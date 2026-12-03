package notification

import (
	"context"
	"time"
)

// Every tenant-owned method takes projectID explicitly and filters by
// (project_id, id). A resource of another project behaves exactly like a
// missing one (ErrXNotFound). Platform-wide workers (outbox, retry
// scheduler) read events/deliveries across projects but always carry the
// row's project_id into every later call.

// NotificationRepository persists notifications and their deliveries.
type NotificationRepository interface {
	GetNotificationByID(ctx context.Context, projectID, id string) (*Notification, error)

	// ListNotifications returns a keyset page, newest first.
	ListNotifications(ctx context.Context, projectID string, limit int, after *PageCursor) ([]*Notification, error)

	GetDeliveryByID(ctx context.Context, projectID, id string) (*NotificationDelivery, error)
	GetDeliveriesByNotificationID(ctx context.Context, projectID, notificationID string) ([]*NotificationDelivery, error)
	GetPendingDeliveriesByNotificationID(ctx context.Context, projectID, notificationID string) ([]*NotificationDelivery, error)

	// CreateNotificationWithDeliveriesAndOutbox stores notification,
	// deliveries, inbox rows, outbox event and (optionally) the
	// idempotency record in ONE transaction. If idem's key already exists
	// it returns the stored record and ErrIdempotencyReplay without
	// writing anything.
	CreateNotificationWithDeliveriesAndOutbox(
		ctx context.Context,
		n *Notification,
		deliveries []*NotificationDelivery,
		event *NotificationOutboxEvent,
		idem *IdempotencyRecord,
	) (*IdempotencyRecord, error)

	// ClaimDelivery atomically moves a due delivery of the expected retry
	// cycle to PROCESSING with processingToken. (false, nil) = not claimable.
	ClaimDelivery(ctx context.Context, projectID, deliveryID, processingToken string, expectedRetryCycle int) (bool, error)

	// CreateDeliveryAttempt locks the delivery (token-checked), enforces
	// the per-cycle limit (ErrMaxRetriesExceeded), increments
	// attempt_count and inserts a PROCESSING attempt, in one transaction.
	CreateDeliveryAttempt(ctx context.Context, projectID, deliveryID, processingToken string, attempt *NotificationDeliveryAttempt) (int, error)

	// FinishAttempt records an attempt's outcome (token-checked).
	FinishAttempt(ctx context.Context, projectID, deliveryID string, attemptNumber int, processingToken, status, providerID, errorCode, errorMessage string) error

	HeartbeatDelivery(ctx context.Context, projectID, deliveryID, processingToken string, expectedRetryCycle int) (bool, error)
	UpdateDeliveryStatus(ctx context.Context, projectID, deliveryID, processingToken string, status DeliveryStatus) error
	UpdateDeliveryProviderID(ctx context.Context, projectID, deliveryID, processingToken, providerID string) error
	UpdateDeliveryRetry(ctx context.Context, projectID, deliveryID, processingToken string, status DeliveryStatus, nextRetryAt time.Time, reason string) error
	MarkDeliveryDeadLettered(ctx context.Context, projectID, deliveryID, processingToken, reason string) error

	GetDeliveryAttempts(ctx context.Context, projectID, deliveryID string) ([]*NotificationDeliveryAttempt, error)

	GetDeadLetterDeliveries(ctx context.Context, projectID string, limit, offset int) ([]*DeadLetterDelivery, error)

	// PrepareDeadLetterRetry moves a dead-lettered delivery to a new retry
	// cycle and inserts DELIVERY_RETRY_REQUESTED, in one transaction.
	PrepareDeadLetterRetry(ctx context.Context, projectID, deliveryID, requestedBy string) (*NotificationDelivery, int, error)

	// ScheduleDueDeliveryRetries is platform-wide (retry scheduler): it moves
	// up to limit due RETRYING deliveries to PENDING and inserts one
	// DELIVERY_RETRY_DUE event each, in one transaction. Safe to run on
	// several replicas at once.
	ScheduleDueDeliveryRetries(ctx context.Context, limit int) (int, error)

	// GetDueDeliveries is platform-wide (lease recovery): lease-expired
	// PROCESSING deliveries of every project.
	GetDueDeliveries(ctx context.Context, limit int) ([]*DueDelivery, error)
}

// PageCursor is a keyset position (strictly older than CreatedAt, ID).
type PageCursor struct {
	CreatedAt time.Time
	ID        string
}

// NotificationOutboxRepository persists notification outbox events.
// Claiming is platform-wide; each event carries its ProjectID.
type NotificationOutboxRepository interface {
	ClaimPending(ctx context.Context, limit int) ([]*NotificationOutboxEvent, error)
	MarkProcessed(ctx context.Context, eventID, processingToken string) error
	MarkFailed(ctx context.Context, eventID, processingToken, reason string, nextRetryAt time.Time) error
	MarkDead(ctx context.Context, eventID, processingToken, reason string) error
	Heartbeat(ctx context.Context, eventID, processingToken string) (bool, error)
}

// InboxRepository reads and updates one user's inbox in one project.
type InboxRepository interface {
	ListForUser(ctx context.Context, projectID, userID string, limit int, after *InboxCursor) ([]*InboxItem, error)
	GetForUser(ctx context.Context, projectID, userID, notificationID string) (*InboxItem, error)
	MarkRead(ctx context.Context, projectID, userID, notificationID string) (time.Time, error)
	MarkAllRead(ctx context.Context, projectID, userID string) (int64, error)
	CountUnread(ctx context.Context, projectID, userID string) (int, error)
}

// PreferenceRepository stores per-project user preferences.
type PreferenceRepository interface {
	GetPreferencesByUserID(ctx context.Context, projectID, userID string) ([]*NotificationPreference, error)
	SavePreferences(ctx context.Context, preferences []*NotificationPreference) error
}

// DeviceRepository stores per-project push devices.
type DeviceRepository interface {
	RegisterDevice(ctx context.Context, device *UserDevice) error
	GetActiveDevicesByUserID(ctx context.Context, projectID, userID string) ([]*UserDevice, error)
	DeactivateUserDevice(ctx context.Context, projectID, userID, deviceID string) error
	DeactivateDeviceByToken(ctx context.Context, projectID, token string) error
}

// RecipientRepository resolves eligible recipients inside one project.
type RecipientRepository interface {
	// EligibleEmailRecipients returns userID -> email for users that may
	// receive notificationType by email. userIDs nil = all project users.
	EligibleEmailRecipients(ctx context.Context, projectID string, def TypeDefinition, userIDs []string) (map[string]string, error)

	// EligiblePushRecipients returns userID -> active FCM tokens.
	EligiblePushRecipients(ctx context.Context, projectID string, def TypeDefinition, userIDs []string) (map[string][]string, error)
}

// ProjectUserRepository stores recipients synced by clients.
type ProjectUserRepository interface {
	// Upsert creates or updates users; nil fields keep stored values.
	Upsert(ctx context.Context, users []*ProjectUser) error
	Get(ctx context.Context, projectID, externalUserID string) (*ProjectUser, error)
	// Delete removes the user, their inbox, preferences and devices, and
	// anonymises their deliveries. Returns ErrUserNotFound if nothing existed.
	Delete(ctx context.Context, projectID, externalUserID string) error
}

// ProjectRepository is the platform-level project store.
type ProjectRepository interface {
	Create(ctx context.Context, p *Project) error
	Get(ctx context.Context, id string) (*Project, error)
	List(ctx context.Context, limit, offset int) ([]*Project, error)
	UpdateStatus(ctx context.Context, id string, status ProjectStatus) (*Project, error)
}

// APIKeyRepository stores API key metadata and hashes.
type APIKeyRepository interface {
	Create(ctx context.Context, k *APIKey) error
	// FindByHash returns the key and its project for authentication.
	FindByHash(ctx context.Context, hash []byte) (*APIKey, *Project, error)
	List(ctx context.Context, projectID string) ([]*APIKey, error)
	Get(ctx context.Context, projectID, keyID string) (*APIKey, error)
	// Revoke sets revoked_at = at (idempotent, keeps the earliest time).
	Revoke(ctx context.Context, projectID, keyID string, at time.Time) error
	TouchLastUsed(ctx context.Context, keyID string, at time.Time) error
}

// TypeRepository stores per-project notification types.
type TypeRepository interface {
	// Get returns the project's types, or DefaultTypeSet if none stored.
	Get(ctx context.Context, projectID string) (TypeSet, error)
	Replace(ctx context.Context, projectID string, types TypeSet) error
}

// ProviderConfigRepository stores encrypted provider configs.
type ProviderConfigRepository interface {
	Get(ctx context.Context, projectID string, channel NotificationChannel) (*ProviderConfig, error)
	List(ctx context.Context, projectID string) ([]*ProviderConfig, error)
	// Upsert inserts or replaces the channel's config and bumps Version.
	Upsert(ctx context.Context, cfg *ProviderConfig) error
	SetVerification(ctx context.Context, projectID string, channel NotificationChannel, version int, status VerificationStatus, errMsg string) error
	Delete(ctx context.Context, projectID string, channel NotificationChannel) error
	// ListByKeyVersionBelow is used by key rotation (platform-wide).
	ListByKeyVersionBelow(ctx context.Context, version int) ([]*ProviderConfig, error)
	UpdateCiphertext(ctx context.Context, id string, ciphertext []byte, keyVersion int) error
}

// AuditEntry is one audited action.
type AuditEntry struct {
	ProjectID  string
	Actor      string
	Action     string
	TargetType string
	TargetID   string
	Metadata   map[string]any
	RequestID  string
}

// AuditRepository appends audit entries.
type AuditRepository interface {
	Record(ctx context.Context, e AuditEntry) error
}
