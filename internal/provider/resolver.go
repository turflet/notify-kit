package provider

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/vishalyadav0987/notifykit/internal/vault"
	domain "github.com/vishalyadav0987/notifykit/notification"
	"github.com/vishalyadav0987/notifykit/notiflog"
)

// Resolver returns the provider adapter of ONE project for one channel.
// There is no global or cross-project fallback: a project without an
// enabled configuration gets a permanent PROVIDER_NOT_CONFIGURED error.
//
// Adapters are cached per (project, channel) and rebuilt when the stored
// config version or encryption key version changes, so credentials are
// decrypted only when a new configuration is first used.
type Resolver struct {
	repo    domain.ProviderConfigRepository
	keys    *vault.Keyring
	factory Factory

	mu    sync.Mutex
	cache map[string]cacheEntry
}

type cacheEntry struct {
	configID   string
	version    int
	keyVersion int
	adapter    any
}

func NewResolver(repo domain.ProviderConfigRepository, keys *vault.Keyring, factory Factory) *Resolver {
	if factory == nil {
		factory = DefaultFactory{}
	}
	return &Resolver{repo: repo, keys: keys, factory: factory, cache: map[string]cacheEntry{}}
}

// Email returns the project's email adapter.
func (r *Resolver) Email(ctx context.Context, projectID string) (domain.EmailProvider, domain.ProviderRef, error) {
	a, ref, err := r.resolve(ctx, projectID, domain.ChannelEmail)
	if err != nil {
		return nil, ref, err
	}
	return a.(domain.EmailProvider), ref, nil
}

// Push returns the project's push adapter.
func (r *Resolver) Push(ctx context.Context, projectID string) (domain.PushProvider, domain.ProviderRef, error) {
	a, ref, err := r.resolve(ctx, projectID, domain.ChannelPush)
	if err != nil {
		return nil, ref, err
	}
	return a.(domain.PushProvider), ref, nil
}

// Build decrypts and builds an adapter for cfg without caching (tests,
// verification).
func (r *Resolver) Build(cfg *domain.ProviderConfig) (any, error) {
	secret, err := r.keys.Decrypt(cfg.EncryptedCredentials, cfg.EncryptionKeyVersion, vault.AAD(cfg.ProjectID, string(cfg.Channel)))
	if err != nil {
		return nil, err
	}
	defer clear(secret)

	if cfg.Channel == domain.ChannelEmail {
		return r.factory.Email(cfg, secret)
	}
	return r.factory.Push(cfg, secret)
}

func (r *Resolver) resolve(ctx context.Context, projectID string, channel domain.NotificationChannel) (any, domain.ProviderRef, error) {
	cfg, err := r.repo.Get(ctx, projectID, channel)
	if errors.Is(err, domain.ErrProviderNotConfigured) {
		return nil, domain.ProviderRef{}, domain.NewProviderError(domain.ProviderErrorPermanent,
			"PROVIDER_NOT_CONFIGURED", fmt.Sprintf("no %s provider configured for this project", channel), nil)
	}
	if err != nil {
		return nil, domain.ProviderRef{}, err // infrastructure error: retried by the queue
	}
	if cfg.ProjectID != projectID {
		return nil, domain.ProviderRef{}, errors.New("provider config project mismatch")
	}

	ref := domain.ProviderRef{Type: cfg.Provider, ConfigID: cfg.ID, ConfigVersion: cfg.Version}
	if !cfg.Enabled {
		return nil, ref, domain.NewProviderError(domain.ProviderErrorPermanent,
			"PROVIDER_DISABLED", fmt.Sprintf("%s provider is disabled for this project", channel), nil)
	}

	key := projectID + "|" + string(channel)

	r.mu.Lock()
	entry, ok := r.cache[key]
	r.mu.Unlock()
	if ok && entry.configID == cfg.ID && entry.version == cfg.Version && entry.keyVersion == cfg.EncryptionKeyVersion {
		return entry.adapter, ref, nil
	}

	adapter, err := r.Build(cfg)
	if err != nil {
		if errors.Is(err, ErrInvalidConfig) {
			return nil, ref, domain.NewProviderError(domain.ProviderErrorPermanent, "PROVIDER_CONFIG_INVALID", "stored provider configuration is invalid", err)
		}
		// Missing/rotated key on this worker: retry rather than fail, so
		// fixing the deployment recovers the deliveries.
		notiflog.From(ctx).Error("provider.credentials_unavailable",
			"project_id", projectID, "channel", channel, "key_version", cfg.EncryptionKeyVersion, notiflog.Err(err))
		return nil, ref, domain.NewProviderError(domain.ProviderErrorTransient, "PROVIDER_CREDENTIALS_UNAVAILABLE",
			"provider credentials could not be decrypted", nil)
	}

	r.mu.Lock()
	r.cache[key] = cacheEntry{configID: cfg.ID, version: cfg.Version, keyVersion: cfg.EncryptionKeyVersion, adapter: adapter}
	r.mu.Unlock()

	return adapter, ref, nil
}
