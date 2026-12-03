// Package notifykit is the composition root of the NotifyKit central,
// multi-tenant notification microservice. Client applications do NOT
// import it: they call the REST API. It is used by cmd/notifykit and tests.
package notifykit

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/hibiken/asynq"

	"github.com/vishalyadav0987/notifykit/internal/app"
	"github.com/vishalyadav0987/notifykit/internal/httpapi"
	"github.com/vishalyadav0987/notifykit/internal/postgres"
	"github.com/vishalyadav0987/notifykit/internal/provider"
	"github.com/vishalyadav0987/notifykit/internal/queue"
	"github.com/vishalyadav0987/notifykit/internal/redisping"
	"github.com/vishalyadav0987/notifykit/internal/vault"
	"github.com/vishalyadav0987/notifykit/internal/worker"
	domain "github.com/vishalyadav0987/notifykit/notification"
	"github.com/vishalyadav0987/notifykit/notiflog"
)

// Options injects test doubles.
type Options struct {
	// ProviderFactory replaces the real Brevo/FCM adapters (tests).
	ProviderFactory provider.Factory
	// Publisher replaces the Asynq publisher (tests).
	Publisher app.DeliveryTaskPublisher
}

// Service wires repositories, use cases, the HTTP API and workers.
type Service struct {
	cfg  Config
	db   *sql.DB
	keys *vault.Keyring

	queueClient *asynq.Client
	names       queue.Names
	publisher   app.DeliveryTaskPublisher

	Notifications *postgres.NotificationRepository
	outbox        *postgres.OutboxRepository
	devices       *postgres.DeviceRepository
	resolver      *provider.Resolver
	providers     *app.ProviderService

	handler http.Handler

	mu      sync.Mutex
	server  *asynq.Server
	cancel  context.CancelFunc
	running sync.WaitGroup
}

// New builds the service on NotifyKit's central database.
func New(cfg Config, db *sql.DB, opts Options) (*Service, error) {
	if err := cfg.applyDefaults(); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("notifykit config: %w", err)
	}

	keys, err := vault.ParseKeyring(cfg.EncryptionKeys, cfg.EncryptionActiveKey)
	if err != nil {
		return nil, err
	}

	s := &Service{cfg: cfg, db: db, keys: keys, names: queue.Names{Prefix: cfg.QueuePrefix}}
	pepper := []byte(cfg.APIKeyPepper)
	repoOpts := postgres.Options{MaxAttemptsPerCycle: cfg.Delivery.MaxAttemptsPerCycle,
		DeliveryLease: cfg.Workers.DeliveryLease, OutboxLease: cfg.Workers.OutboxLease}

	s.Notifications = postgres.NewNotificationRepository(db, repoOpts)
	s.outbox = postgres.NewOutboxRepository(db, repoOpts)
	s.devices = postgres.NewDeviceRepository(db)
	users := postgres.NewProjectUserRepository(db)
	types := postgres.NewTypeRepository(db)
	apiKeys := postgres.NewAPIKeyRepository(db)
	audit := postgres.NewAuditRepository(db)
	providerRepo := postgres.NewProviderConfigRepository(db)

	s.resolver = provider.NewResolver(providerRepo, keys, opts.ProviderFactory)
	s.providers = app.NewProviderService(providerRepo, keys, s.resolver, audit)

	s.publisher = opts.Publisher
	if s.publisher == nil {
		s.queueClient = asynq.NewClient(s.redisOpt())
		s.publisher = queue.NewPublisher(s.queueClient, s.names, cfg.Workers.AsynqMaxRetry, cfg.Workers.TaskTimeout)
	}

	keySvc := app.NewKeyService(apiKeys, audit, pepper)
	s.handler = httpapi.New(httpapi.Services{
		Auth: app.NewAuthenticator(apiKeys, pepper),
		Send: app.NewSendNotificationUseCase(s.Notifications, postgres.NewRecipientRepository(db), users, types, s.Notifications,
			app.NewTemplateRenderer(postgres.NewTemplateRepository(db))),
		Query:     app.NewQueryService(s.Notifications),
		Users:     app.NewUserService(users, postgres.NewInboxRepository(db), postgres.NewPreferenceRepository(db), s.devices, types),
		DLQ:       app.NewDLQService(s.Notifications),
		Keys:      keySvc,
		Providers: s.providers,
		Types:     app.NewTypeService(types, audit),
		Projects:  app.NewProjectService(postgres.NewProjectRepository(db), keySvc, audit),
		Stats:     postgres.NewStatsRepository(db),
	}, httpapi.Config{
		PlatformToken:  cfg.PlatformToken,
		RateLimitRPS:   cfg.RateLimitRPS,
		RateLimitBurst: cfg.RateLimitBurst,
		Readiness:      s.readiness,
	}).Handler()

	return s, nil
}

// Handler is the REST API (also serves /healthz and /readyz).
func (s *Service) Handler() http.Handler { return s.handler }

// readiness: the API role needs PostgreSQL; workers also need Redis.
func (s *Service) readiness(ctx context.Context) map[string]error {
	out := map[string]error{"postgres": s.db.PingContext(ctx)}
	if s.cfg.Role != RoleAPI && s.queueClient != nil {
		out["redis"] = redisping.Ping(ctx, s.cfg.RedisAddr, s.cfg.RedisUsername, s.cfg.RedisPassword, s.cfg.redisTLS())
	}
	return out
}

// DeliveryProcessor exposes the delivery use case (tests, custom queues).
func (s *Service) DeliveryProcessor() *app.ProcessDeliveryUseCase {
	return app.NewProcessDeliveryUseCase(s.Notifications, s.resolver, s.devices, s.cfg.Delivery)
}

// OutboxProcessor exposes the outbox use case (tests).
func (s *Service) OutboxProcessor() (*app.ProcessOutboxEventUseCase, error) {
	d := app.NewOutboxEventDispatcher()
	if err := d.Register(domain.OutboxEventNotificationCreated,
		app.NewNotificationCreatedEventHandler(s.Notifications, s.publisher)); err != nil {
		return nil, err
	}
	if err := d.Register(domain.OutboxEventDeliveryRetryRequested,
		app.NewDeliveryRetryEventHandler(app.NewProcessDeliveryRetryEventUseCase(s.Notifications, s.publisher))); err != nil {
		return nil, err
	}
	if err := d.Register(domain.OutboxEventDeliveryRetryDue,
		app.NewDeliveryRetryDueEventHandler(app.NewProcessDeliveryRetryDueUseCase(s.Notifications, s.publisher))); err != nil {
		return nil, err
	}
	return app.NewProcessOutboxEventUseCase(s.outbox, d, app.NewOutboxHeartbeat(s.outbox)), nil
}

// OutboxRepository exposes outbox claiming (tests).
func (s *Service) OutboxRepository() domain.NotificationOutboxRepository { return s.outbox }

// RetryScheduler moves due automatic retries into the outbox.
func (s *Service) RetryScheduler() *app.DeliveryRetryScheduler {
	return app.NewDeliveryRetryScheduler(s.Notifications, s.cfg.Workers.RetryBatchSize)
}

// LeaseRecovery republishes deliveries abandoned by crashed workers.
func (s *Service) LeaseRecovery() *app.PublishDueDeliveriesUseCase {
	return app.NewPublishDueDeliveriesUseCase(s.Notifications, s.publisher, s.cfg.Workers.RetryBatchSize)
}

// ReencryptCredentials moves all provider secrets to the active key.
func (s *Service) ReencryptCredentials(ctx context.Context) (int, error) {
	return s.providers.ReencryptAll(ctx)
}

// StartWorkers starts the outbox worker, retry scheduler, lease recovery,
// idempotency cleanup and the Asynq delivery server.
func (s *Service) StartWorkers(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		return errors.New("workers already started")
	}
	if s.queueClient == nil {
		return errors.New("workers need the Asynq publisher")
	}

	outboxUC, err := s.OutboxProcessor()
	if err != nil {
		return err
	}
	ow, err := worker.NewWorker(s.outbox, outboxUC, s.cfg.Workers.OutboxBatchSize, s.cfg.Workers.OutboxPollInterval)
	if err != nil {
		return err
	}

	mux := asynq.NewServeMux()
	if err := queue.RegisterHandlers(mux, s.names, s.DeliveryProcessor()); err != nil {
		return err
	}
	server := queue.NewServer(s.redisOpt(), s.names, s.cfg.Workers.Concurrency)
	if err := server.Start(mux); err != nil {
		return fmt.Errorf("start asynq server: %w", err)
	}

	wctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.server, s.cancel = server, cancel
	retry, recovery := s.RetryScheduler(), s.LeaseRecovery()

	s.running.Add(4)
	go func() { defer s.running.Done(); _ = ow.Run(wctx) }()
	go func() {
		defer s.running.Done()
		worker.Poll(wctx, "retry_scheduler", s.cfg.Workers.RetryPollInterval, retry.Execute)
	}()
	go func() {
		defer s.running.Done()
		worker.Poll(wctx, "lease_recovery", s.cfg.Workers.RetryPollInterval, recovery.Execute)
	}()
	go func() {
		defer s.running.Done()
		worker.Poll(wctx, "idempotency_cleanup", s.cfg.Workers.RetryPollInterval*60, func(c context.Context) (int, error) {
			return s.Notifications.DeleteExpiredIdempotencyKeys(c, 1000)
		})
	}()

	notiflog.L().Info("notifykit.workers_started", "queues", s.names.ServerQueues())
	return nil
}

// Shutdown stops pollers, drains in-flight tasks and closes the client.
func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	cancel, server := s.cancel, s.server
	s.cancel, s.server = nil, nil
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	done := make(chan struct{})
	go func() {
		if server != nil {
			server.Shutdown()
		}
		s.running.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	if s.queueClient != nil {
		return s.queueClient.Close()
	}
	return nil
}

func (s *Service) redisOpt() asynq.RedisClientOpt {
	return asynq.RedisClientOpt{Addr: s.cfg.RedisAddr, Username: s.cfg.RedisUsername,
		Password: s.cfg.RedisPassword, DB: s.cfg.RedisDB, TLSConfig: s.cfg.redisTLS()}
}
