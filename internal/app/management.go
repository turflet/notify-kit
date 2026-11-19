package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/vishalyadav0987/notifykit/internal/apikey"
	"github.com/vishalyadav0987/notifykit/internal/provider"
	"github.com/vishalyadav0987/notifykit/internal/vault"
	domain "github.com/vishalyadav0987/notifykit/notification"
	"github.com/vishalyadav0987/notifykit/notiflog"
)

var (
	ErrUnauthenticated   = errors.New("invalid, expired or revoked api key")
	ErrScopeEscalation   = errors.New("a key cannot grant management scopes it does not hold")
	ErrInvalidInput      = errors.New("invalid input")
	ErrVaultUnavailable  = errors.New("credential encryption is not configured")
	ErrCannotRevokeSelf  = errors.New("a key cannot revoke itself; rotate it or use another key")
	ErrProviderMismatch  = errors.New("provider does not serve this channel")
	MaxRotationOverlap   = 7 * 24 * time.Hour
	DefaultRotateOverlap = 24 * time.Hour
)

// Actor identifies who performs a management action: the platform
// operator ("platform") or a project key ("key:<id>").
type Actor struct {
	Name   string
	Scopes []domain.Scope // nil for the platform operator (all scopes)
}

func PlatformActor() Actor { return Actor{Name: "platform"} }

func KeyActor(pc domain.ProjectContext) Actor { return Actor{Name: pc.Actor(), Scopes: pc.Scopes} }

// ---------------------------------------------------------------- auth

// Authenticator turns a raw API key into an immutable ProjectContext.
type Authenticator struct {
	keys   domain.APIKeyRepository
	pepper []byte
	now    func() time.Time
}

func NewAuthenticator(keys domain.APIKeyRepository, pepper []byte) *Authenticator {
	return &Authenticator{keys: keys, pepper: pepper, now: time.Now}
}

// Authenticate never reveals why a key failed (missing, revoked, expired,
// suspended project all return ErrUnauthenticated).
func (a *Authenticator) Authenticate(ctx context.Context, raw string) (domain.ProjectContext, error) {
	if apikey.Validate(raw) != nil {
		return domain.ProjectContext{}, ErrUnauthenticated
	}
	k, p, err := a.keys.FindByHash(ctx, apikey.Hash(a.pepper, raw))
	if errors.Is(err, domain.ErrAPIKeyNotFound) {
		return domain.ProjectContext{}, ErrUnauthenticated
	}
	if err != nil {
		return domain.ProjectContext{}, err
	}
	now := a.now()
	if !k.Active(now) || p.Status != domain.ProjectActive {
		return domain.ProjectContext{}, ErrUnauthenticated
	}
	if err := a.keys.TouchLastUsed(ctx, k.ID, now); err != nil {
		notiflog.From(ctx).Warn("api_key.touch_failed", notiflog.Err(err))
	}
	return domain.ProjectContext{ProjectID: k.ProjectID, ProjectSlug: p.Slug, KeyID: k.ID,
		Scopes: slices.Clone(k.Scopes)}, nil
}

// ---------------------------------------------------------------- keys

type KeyService struct {
	keys   domain.APIKeyRepository
	audit  domain.AuditRepository
	pepper []byte
}

func NewKeyService(keys domain.APIKeyRepository, audit domain.AuditRepository, pepper []byte) *KeyService {
	return &KeyService{keys: keys, audit: audit, pepper: pepper}
}

type CreateKeyInput struct {
	Name        string
	Scopes      []domain.Scope
	Environment string
	ExpiresAt   *time.Time
}

// CreatedKey carries the raw secret, shown once.
type CreatedKey struct {
	Key *domain.APIKey
	Raw string
}

func (s *KeyService) Create(ctx context.Context, actor Actor, projectID string, in CreateKeyInput, requestID string) (*CreatedKey, error) {
	return s.create(ctx, actor, projectID, in, "", requestID)
}

func (s *KeyService) create(ctx context.Context, actor Actor, projectID string, in CreateKeyInput, rotatedFrom, requestID string) (*CreatedKey, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 100 {
		return nil, fmt.Errorf("%w: name is required (max 100 chars)", ErrInvalidInput)
	}
	if in.Environment == "" {
		in.Environment = apikey.EnvLive
	}
	if len(in.Scopes) == 0 {
		return nil, fmt.Errorf("%w: at least one scope is required", ErrInvalidInput)
	}
	seen := map[domain.Scope]bool{}
	for _, sc := range in.Scopes {
		if !domain.ValidScope(sc) || seen[sc] {
			return nil, fmt.Errorf("%w: unknown or duplicate scope %q", ErrInvalidInput, sc)
		}
		seen[sc] = true
		// keys:manage may grant any data-plane scope, but a management
		// scope only if the actor holds it.
		if actor.Scopes != nil && !slices.Contains(domain.DataScopes(), sc) && !slices.Contains(actor.Scopes, sc) {
			return nil, ErrScopeEscalation
		}
	}
	if in.ExpiresAt != nil && !in.ExpiresAt.After(time.Now()) {
		return nil, fmt.Errorf("%w: expires_at must be in the future", ErrInvalidInput)
	}

	g, err := apikey.Generate(in.Environment)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	k := &domain.APIKey{ID: uuid.NewString(), ProjectID: projectID, Name: in.Name, Prefix: g.Prefix, Last4: g.Last4,
		Hash: apikey.Hash(s.pepper, g.Raw), Scopes: in.Scopes, Environment: in.Environment, ExpiresAt: in.ExpiresAt,
		RotatedFromKeyID: rotatedFrom, CreatedBy: actor.Name}
	if err := s.keys.Create(ctx, k); err != nil {
		return nil, err
	}
	s.record(ctx, projectID, actor, "api_key.created", k.ID, map[string]any{"name": k.Name, "scopes": k.Scopes, "rotated_from": rotatedFrom}, requestID)
	return &CreatedKey{Key: k, Raw: g.Raw}, nil
}

func (s *KeyService) List(ctx context.Context, projectID string) ([]*domain.APIKey, error) {
	return s.keys.List(ctx, projectID)
}

func (s *KeyService) Revoke(ctx context.Context, actor Actor, projectID, keyID, requestID string) error {
	if actor.Name == "key:"+keyID {
		return ErrCannotRevokeSelf
	}
	if err := s.keys.Revoke(ctx, projectID, keyID, time.Now()); err != nil {
		return err
	}
	s.record(ctx, projectID, actor, "api_key.revoked", keyID, nil, requestID)
	return nil
}

// Rotate issues a new key with the old key's name, scopes and environment
// and schedules the old key to stop working after overlap (deliberate
// overlap so clients can switch without downtime). overlap 0 = immediate.
func (s *KeyService) Rotate(ctx context.Context, actor Actor, projectID, keyID string, overlap time.Duration, requestID string) (*CreatedKey, time.Time, error) {
	if overlap < 0 || overlap > MaxRotationOverlap {
		return nil, time.Time{}, fmt.Errorf("%w: overlap must be between 0 and %s", ErrInvalidInput, MaxRotationOverlap)
	}
	old, err := s.keys.Get(ctx, projectID, keyID)
	if err != nil {
		return nil, time.Time{}, err
	}
	if !old.Active(time.Now()) {
		return nil, time.Time{}, domain.ErrAPIKeyNotFound
	}
	created, err := s.create(ctx, actor, projectID, CreateKeyInput{Name: old.Name, Scopes: old.Scopes,
		Environment: old.Environment, ExpiresAt: old.ExpiresAt}, old.ID, requestID)
	if err != nil {
		return nil, time.Time{}, err
	}
	revokeAt := time.Now().Add(overlap)
	if err := s.keys.Revoke(ctx, projectID, old.ID, revokeAt); err != nil {
		return nil, time.Time{}, err
	}
	s.record(ctx, projectID, actor, "api_key.rotated", old.ID, map[string]any{"new_key_id": created.Key.ID, "old_key_revoked_at": revokeAt}, requestID)
	return created, revokeAt, nil
}

func (s *KeyService) record(ctx context.Context, projectID string, actor Actor, action, target string, meta map[string]any, requestID string) {
	recordAudit(ctx, s.audit, domain.AuditEntry{ProjectID: projectID, Actor: actor.Name, Action: action,
		TargetType: "api_key", TargetID: target, Metadata: meta, RequestID: requestID})
}

func recordAudit(ctx context.Context, audit domain.AuditRepository, e domain.AuditEntry) {
	if audit == nil {
		return
	}
	if err := audit.Record(ctx, e); err != nil {
		notiflog.From(ctx).Error("audit.record_failed", "action", e.Action, notiflog.Err(err))
	}
}

// -------------------------------------------------------------- providers

type ProviderService struct {
	repo     domain.ProviderConfigRepository
	keys     *vault.Keyring
	resolver *provider.Resolver
	audit    domain.AuditRepository
}

func NewProviderService(repo domain.ProviderConfigRepository, keys *vault.Keyring, resolver *provider.Resolver, audit domain.AuditRepository) *ProviderService {
	return &ProviderService{repo: repo, keys: keys, resolver: resolver, audit: audit}
}

type PutProviderInput struct {
	Provider    domain.ProviderType
	Settings    map[string]any
	Credentials map[string]any
	Enabled     *bool
}

// Put validates, encrypts (AAD = project|channel) and stores the channel's
// provider. The response never contains the secret.
func (s *ProviderService) Put(ctx context.Context, actor Actor, projectID string, channel domain.NotificationChannel, in PutProviderInput, requestID string) (*domain.ProviderConfig, error) {
	if !s.keys.Enabled() {
		return nil, ErrVaultUnavailable
	}
	if ch, ok := in.Provider.ChannelOf(); !ok || ch != channel {
		return nil, ErrProviderMismatch
	}
	settings, secret, hint, err := provider.Normalize(in.Provider, in.Settings, in.Credentials)
	if err != nil {
		return nil, err
	}
	defer clear(secret)

	ciphertext, keyVersion, err := s.keys.Encrypt(secret, vault.AAD(projectID, string(channel)))
	if err != nil {
		return nil, err
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	cfg := &domain.ProviderConfig{ProjectID: projectID, Channel: channel, Provider: in.Provider, Config: settings,
		EncryptedCredentials: ciphertext, EncryptionKeyVersion: keyVersion, CredentialsHint: hint, Enabled: enabled}
	if err := s.repo.Upsert(ctx, cfg); err != nil {
		return nil, err
	}
	recordAudit(ctx, s.audit, domain.AuditEntry{ProjectID: projectID, Actor: actor.Name, Action: "provider.updated",
		TargetType: "provider_config", TargetID: string(channel), RequestID: requestID,
		Metadata: map[string]any{"provider": in.Provider, "version": cfg.Version, "enabled": enabled}})
	return cfg, nil
}

func (s *ProviderService) List(ctx context.Context, projectID string) ([]*domain.ProviderConfig, error) {
	return s.repo.List(ctx, projectID)
}

func (s *ProviderService) Delete(ctx context.Context, actor Actor, projectID string, channel domain.NotificationChannel, requestID string) error {
	if err := s.repo.Delete(ctx, projectID, channel); err != nil {
		return err
	}
	recordAudit(ctx, s.audit, domain.AuditEntry{ProjectID: projectID, Actor: actor.Name, Action: "provider.deleted",
		TargetType: "provider_config", TargetID: string(channel), RequestID: requestID})
	return nil
}

// Test verifies credentials without sending (SMTP AUTH / OAuth token) and
// records the result on the config version that was tested.
func (s *ProviderService) Test(ctx context.Context, actor Actor, projectID string, channel domain.NotificationChannel, requestID string) (*domain.ProviderConfig, error) {
	cfg, err := s.repo.Get(ctx, projectID, channel)
	if err != nil {
		return nil, err
	}
	adapter, err := s.resolver.Build(cfg)
	if err != nil {
		return nil, ErrVaultUnavailable
	}

	status, msg := domain.VerificationVerified, ""
	if v, ok := adapter.(domain.Verifier); ok {
		vctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		err := v.Verify(vctx)
		cancel()
		if err != nil {
			status, msg = domain.VerificationFailed, safeProviderMessage(err)
		}
	}
	if err := s.repo.SetVerification(ctx, projectID, channel, cfg.Version, status, msg); err != nil {
		return nil, err
	}
	recordAudit(ctx, s.audit, domain.AuditEntry{ProjectID: projectID, Actor: actor.Name, Action: "provider.tested",
		TargetType: "provider_config", TargetID: string(channel), RequestID: requestID,
		Metadata: map[string]any{"status": status, "version": cfg.Version}})
	return s.repo.Get(ctx, projectID, channel)
}

// safeProviderMessage exposes the classification, not provider internals.
func safeProviderMessage(err error) string {
	if pe, ok := domain.IsProviderError(err); ok {
		return pe.Code + ": " + pe.Message
	}
	return "verification failed"
}

// ReencryptAll moves every credential to the active key version.
func (s *ProviderService) ReencryptAll(ctx context.Context) (int, error) {
	if !s.keys.Enabled() {
		return 0, ErrVaultUnavailable
	}
	cfgs, err := s.repo.ListByKeyVersionBelow(ctx, s.keys.ActiveVersion())
	if err != nil {
		return 0, err
	}
	n := 0
	for _, c := range cfgs {
		aad := vault.AAD(c.ProjectID, string(c.Channel))
		plain, err := s.keys.Decrypt(c.EncryptedCredentials, c.EncryptionKeyVersion, aad)
		if err != nil {
			return n, fmt.Errorf("decrypt %s/%s: %w", c.ProjectID, c.Channel, err)
		}
		ct, v, err := s.keys.Encrypt(plain, aad)
		clear(plain)
		if err != nil {
			return n, err
		}
		if err := s.repo.UpdateCiphertext(ctx, c.ID, ct, v); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// ------------------------------------------------------------------ types

type TypeService struct {
	repo  domain.TypeRepository
	audit domain.AuditRepository
}

func NewTypeService(repo domain.TypeRepository, audit domain.AuditRepository) *TypeService {
	return &TypeService{repo: repo, audit: audit}
}

func (s *TypeService) Get(ctx context.Context, projectID string) (domain.TypeSet, error) {
	return s.repo.Get(ctx, projectID)
}

func (s *TypeService) Replace(ctx context.Context, actor Actor, projectID string, defs []domain.TypeDefinition, requestID string) (domain.TypeSet, error) {
	set, err := domain.NewTypeSet(defs)
	if err != nil {
		return domain.TypeSet{}, fmt.Errorf("%w: %v", ErrInvalidSendRequest, err)
	}
	if err := s.repo.Replace(ctx, projectID, set); err != nil {
		return domain.TypeSet{}, err
	}
	recordAudit(ctx, s.audit, domain.AuditEntry{ProjectID: projectID, Actor: actor.Name, Action: "types.replaced",
		TargetType: "notification_types", TargetID: projectID, RequestID: requestID, Metadata: map[string]any{"count": len(defs)}})
	return set, nil
}

// --------------------------------------------------------------- projects

type ProjectService struct {
	projects domain.ProjectRepository
	keys     *KeyService
	audit    domain.AuditRepository
}

func NewProjectService(projects domain.ProjectRepository, keys *KeyService, audit domain.AuditRepository) *ProjectService {
	return &ProjectService{projects: projects, keys: keys, audit: audit}
}

// CreatedProject returns the bootstrap keys (raw values shown once).
type CreatedProject struct {
	Project       *domain.Project
	ManagementKey *CreatedKey
	ServerKey     *CreatedKey
}

// Create registers a project with one management key and one server
// (data-plane) key, so the two roles are separate from day one.
func (s *ProjectService) Create(ctx context.Context, slug, name, environment, requestID string) (*CreatedProject, error) {
	slug, name = strings.TrimSpace(slug), strings.TrimSpace(name)
	if !domain.ValidSlug(slug) {
		return nil, domain.ErrInvalidSlug
	}
	if name == "" || len(name) > 200 {
		return nil, fmt.Errorf("%w: name is required (max 200 chars)", ErrInvalidInput)
	}
	p := &domain.Project{ID: uuid.NewString(), Slug: slug, Name: name, Status: domain.ProjectActive}
	if err := s.projects.Create(ctx, p); err != nil {
		return nil, err
	}
	actor := PlatformActor()
	mgmt, err := s.keys.Create(ctx, actor, p.ID, CreateKeyInput{Name: "management", Scopes: domain.ManagementScopes(), Environment: environment}, requestID)
	if err != nil {
		return nil, err
	}
	server, err := s.keys.Create(ctx, actor, p.ID, CreateKeyInput{Name: "server", Scopes: domain.DataScopes(), Environment: environment}, requestID)
	if err != nil {
		return nil, err
	}
	recordAudit(ctx, s.audit, domain.AuditEntry{ProjectID: p.ID, Actor: actor.Name, Action: "project.created",
		TargetType: "project", TargetID: p.ID, RequestID: requestID, Metadata: map[string]any{"slug": slug}})
	return &CreatedProject{Project: p, ManagementKey: mgmt, ServerKey: server}, nil
}

func (s *ProjectService) Get(ctx context.Context, id string) (*domain.Project, error) {
	return s.projects.Get(ctx, id)
}

func (s *ProjectService) List(ctx context.Context, limit, offset int) ([]*domain.Project, error) {
	return s.projects.List(ctx, clampLimit(limit), max(offset, 0))
}

func (s *ProjectService) SetStatus(ctx context.Context, id string, status domain.ProjectStatus, requestID string) (*domain.Project, error) {
	if status != domain.ProjectActive && status != domain.ProjectSuspended {
		return nil, fmt.Errorf("%w: status must be ACTIVE or SUSPENDED", ErrInvalidInput)
	}
	p, err := s.projects.UpdateStatus(ctx, id, status)
	if err != nil {
		return nil, err
	}
	recordAudit(ctx, s.audit, domain.AuditEntry{ProjectID: id, Actor: "platform", Action: "project.status_changed",
		TargetType: "project", TargetID: id, RequestID: requestID, Metadata: map[string]any{"status": status}})
	return p, nil
}
