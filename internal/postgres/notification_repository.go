package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	domain "github.com/vishalyadav0987/notifykit/notification"
)

// NotificationRepository: notifications, deliveries, attempts, DLQ.
type NotificationRepository struct {
	db                  *sql.DB
	maxAttemptsPerCycle int
	lease               string
}

var _ domain.NotificationRepository = (*NotificationRepository)(nil)

func NewNotificationRepository(db *sql.DB, opts Options) *NotificationRepository {
	opts = opts.WithDefaults()
	return &NotificationRepository{
		db:                  db,
		maxAttemptsPerCycle: opts.MaxAttemptsPerCycle,
		lease:               intervalParam(opts.DeliveryLease),
	}
}

// ------------------------------------------------------------ notifications

const notificationColumns = `
	id, project_id, type, COALESCE(title, ''), COALESCE(body, ''),
	COALESCE(html_body, ''), COALESCE(NULLIF(email_subject, ''), title, ''), target_type, target_user_ids, channels,
	priority, metadata, scheduled_at, created_at, updated_at`

func scanNotification(row rowScanner) (*domain.Notification, error) {
	var (
		n                                     domain.Notification
		typ, targetType, priority             string
		targetJSON, channelsJSON, metadataRaw []byte
		scheduledAt                           sql.NullTime
	)

	if err := row.Scan(&n.ID, &n.ProjectID, &typ, &n.Title, &n.Body, &n.HTMLBody, &n.EmailSubject,
		&targetType, &targetJSON, &channelsJSON, &priority, &metadataRaw,
		&scheduledAt, &n.CreatedAt, &n.UpdatedAt); err != nil {
		return nil, err
	}

	n.Type = domain.NotificationType(typ)
	n.Priority = domain.NotificationPriority(priority)
	n.Target.Type = domain.NotificationTargetType(targetType)
	n.ScheduledAt = nullTime(scheduledAt)

	if err := json.Unmarshal(targetJSON, &n.Target.UserIDs); err != nil {
		return nil, fmt.Errorf("decode target: %w", err)
	}
	if err := json.Unmarshal(channelsJSON, &n.Channels); err != nil {
		return nil, fmt.Errorf("decode channels: %w", err)
	}
	if err := json.Unmarshal(metadataRaw, &n.Metadata); err != nil {
		return nil, fmt.Errorf("decode metadata: %w", err)
	}

	return &n, nil
}

func (r *NotificationRepository) GetNotificationByID(ctx context.Context, projectID, id string) (*domain.Notification, error) {
	n, err := scanNotification(r.db.QueryRowContext(ctx,
		`SELECT `+notificationColumns+` FROM notifications WHERE project_id = $1 AND id = $2`,
		projectID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotificationNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get notification: %w", err)
	}
	return n, nil
}

func (r *NotificationRepository) ListNotifications(ctx context.Context, projectID string, limit int, after *domain.PageCursor) ([]*domain.Notification, error) {
	if limit <= 0 {
		return nil, domain.ErrInvalidPagination
	}

	query := `SELECT ` + notificationColumns + ` FROM notifications WHERE project_id = $1`
	args := []any{projectID, limit}
	if after != nil {
		query += ` AND (created_at, id) < ($3, $4)`
		args = append(args, after.CreatedAt, after.ID)
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT $2`

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list notifications: %w", err)
	}
	defer rows.Close()

	out := make([]*domain.Notification, 0, limit)
	for rows.Next() {
		n, err := scanNotification(rows)
		if err != nil {
			return nil, fmt.Errorf("scan notification: %w", err)
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// CreateNotificationWithDeliveriesAndOutbox writes everything in one
// transaction. With idem set, the idempotency row is inserted FIRST: a
// concurrent request with the same key blocks on the unique index until
// this transaction ends, then sees the stored record (replay) instead of
// creating a second notification.
func (r *NotificationRepository) CreateNotificationWithDeliveriesAndOutbox(
	ctx context.Context,
	n *domain.Notification,
	deliveries []*domain.NotificationDelivery,
	event *domain.NotificationOutboxEvent,
	idem *domain.IdempotencyRecord,
) (*domain.IdempotencyRecord, error) {

	if n == nil || n.ProjectID == "" {
		return nil, domain.ErrInvalidNotification
	}
	if len(deliveries) == 0 {
		return nil, domain.ErrNoRecipients
	}
	if event == nil {
		return nil, errors.New("outbox event is required")
	}
	for _, d := range deliveries {
		if d.ProjectID != n.ProjectID || d.NotificationID != n.ID {
			return nil, fmt.Errorf("delivery %s does not belong to notification %s/%s", d.ID, n.ProjectID, n.ID)
		}
	}
	if event.ProjectID != n.ProjectID {
		return nil, errors.New("outbox event project mismatch")
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	if idem != nil {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO idempotency_keys (project_id, idempotency_key, request_hash, notification_id,
			                              status_code, response, created_at, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6::jsonb, NOW(), $7)
			ON CONFLICT (project_id, idempotency_key) DO NOTHING`,
			idem.ProjectID, idem.Key, idem.RequestHash, idem.NotificationID,
			idem.StatusCode, string(idem.Response), idem.ExpiresAt)
		if err != nil {
			return nil, fmt.Errorf("insert idempotency key: %w", err)
		}
		if inserted, err := rowsAffected(res); err != nil {
			return nil, err
		} else if inserted == 0 {
			_ = tx.Rollback()
			existing, err := r.GetIdempotencyRecord(ctx, idem.ProjectID, idem.Key)
			if err != nil {
				return nil, err
			}
			return existing, domain.ErrIdempotencyReplay
		}
	}

	targetJSON, err := jsonParam(n.Target.UserIDs, "[]")
	if err != nil {
		return nil, err
	}
	channelsJSON, err := jsonParam(n.Channels, "[]")
	if err != nil {
		return nil, err
	}
	metadataJSON, err := jsonParam(n.Metadata, "{}")
	if err != nil {
		return nil, err
	}
	templateVarsJSON, err := jsonParam(n.TemplateVars, "{}")
	if err != nil {
		return nil, err
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO notifications (id, project_id, type, title, body, email_subject, html_body,
		                           target_type, target_user_ids, channels, priority, metadata,
		                           scheduled_at, created_at, updated_at, template_name, template_vars)
		VALUES ($1, $2, $3, $4, $5, $15, $6, $7, $8::jsonb, $9::jsonb, $10, $11::jsonb, $12, $13, $14, $16, $17::jsonb)`,
		n.ID, n.ProjectID, n.Type, n.Title, n.Body, n.HTMLBody, n.Target.Type,
		targetJSON, channelsJSON, n.Priority, metadataJSON, n.ScheduledAt, n.CreatedAt, n.UpdatedAt,
		n.EmailSubject, n.Template, templateVarsJSON,
	); err != nil {
		return nil, fmt.Errorf("insert notification: %w", err)
	}

	// Batched multi-row insert: one round trip per 500 deliveries.
	const batch = 500
	for start := 0; start < len(deliveries); start += batch {
		end := min(start+batch, len(deliveries))
		var sb strings.Builder
		args := make([]any, 0, (end-start)*8)
		sb.WriteString(`INSERT INTO notification_deliveries
			(id, project_id, notification_id, user_id, channel, status, recipient, created_at, updated_at) VALUES `)
		for i, d := range deliveries[start:end] {
			if i > 0 {
				sb.WriteString(",")
			}
			p := i * 8
			fmt.Fprintf(&sb, "($%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d)", p+1, p+2, p+3, p+4, p+5, p+6, p+7, p+8, p+8)
			args = append(args, d.ID, d.ProjectID, d.NotificationID, d.UserID, d.Channel, d.Status, d.Recipient, d.CreatedAt)
		}
		if _, err := tx.ExecContext(ctx, sb.String(), args...); err != nil {
			return nil, fmt.Errorf("insert deliveries: %w", err)
		}
	}

	seen := make(map[string]struct{}, len(deliveries))
	inbox := make([]string, 0, len(deliveries))
	for _, d := range deliveries {
		if _, ok := seen[d.UserID]; !ok {
			seen[d.UserID] = struct{}{}
			inbox = append(inbox, d.UserID)
		}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO user_notifications (project_id, user_id, notification_id, created_at)
		SELECT $1, u, $3, $4 FROM unnest($2::text[]) AS u
		ON CONFLICT DO NOTHING`,
		n.ProjectID, textArray(inbox), n.ID, n.CreatedAt,
	); err != nil {
		return nil, fmt.Errorf("insert inbox rows: %w", err)
	}

	if err := insertOutboxEvent(ctx, tx, event); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}

	return idem, nil
}

// GetIdempotencyRecord returns an unexpired record or ErrNotFound-like nil.
func (r *NotificationRepository) GetIdempotencyRecord(ctx context.Context, projectID, key string) (*domain.IdempotencyRecord, error) {
	rec := &domain.IdempotencyRecord{ProjectID: projectID, Key: key}
	err := r.db.QueryRowContext(ctx, `
		SELECT request_hash, notification_id, status_code, response, created_at, expires_at
		FROM idempotency_keys WHERE project_id = $1 AND idempotency_key = $2`,
		projectID, key,
	).Scan(&rec.RequestHash, &rec.NotificationID, &rec.StatusCode, &rec.Response, &rec.CreatedAt, &rec.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get idempotency key: %w", err)
	}
	return rec, nil
}

// DeleteExpiredIdempotencyKeys removes records past expires_at.
func (r *NotificationRepository) DeleteExpiredIdempotencyKeys(ctx context.Context, limit int) (int, error) {
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM idempotency_keys WHERE ctid IN (
			SELECT ctid FROM idempotency_keys WHERE expires_at < NOW() LIMIT $1)`, limit)
	if err != nil {
		return 0, fmt.Errorf("delete expired idempotency keys: %w", err)
	}
	n, err := rowsAffected(res)
	return int(n), err
}

// --------------------------------------------------------------- deliveries

const deliveryColumns = `
	id, project_id, notification_id, user_id, channel, status, recipient,
	COALESCE(provider_id, ''), COALESCE(failure_reason, ''), attempt_count,
	retry_cycle, next_retry_at, sent_at, delivered_at, dead_lettered_at,
	created_at, updated_at`

// deliveryColumnsD is deliveryColumns qualified with alias d.
const deliveryColumnsD = `
	d.id, d.project_id, d.notification_id, d.user_id, d.channel, d.status, d.recipient,
	COALESCE(d.provider_id, ''), COALESCE(d.failure_reason, ''), d.attempt_count,
	d.retry_cycle, d.next_retry_at, d.sent_at, d.delivered_at, d.dead_lettered_at,
	d.created_at, d.updated_at`

func scanDelivery(row rowScanner) (*domain.NotificationDelivery, error) {
	var (
		d                                  domain.NotificationDelivery
		channel, status                    string
		nextRetry, sent, delivered, deadAt sql.NullTime
	)
	if err := row.Scan(&d.ID, &d.ProjectID, &d.NotificationID, &d.UserID, &channel, &status,
		&d.Recipient, &d.ProviderID, &d.FailureReason, &d.AttemptCount, &d.RetryCycle,
		&nextRetry, &sent, &delivered, &deadAt, &d.CreatedAt, &d.UpdatedAt); err != nil {
		return nil, err
	}
	d.Channel = domain.NotificationChannel(channel)
	d.Status = domain.DeliveryStatus(status)
	d.NextRetryAt, d.SentAt, d.DeliveredAt, d.DeadLetteredAt = nullTime(nextRetry), nullTime(sent), nullTime(delivered), nullTime(deadAt)
	return &d, nil
}

func (r *NotificationRepository) GetDeliveryByID(ctx context.Context, projectID, id string) (*domain.NotificationDelivery, error) {
	d, err := scanDelivery(r.db.QueryRowContext(ctx,
		`SELECT `+deliveryColumns+` FROM notification_deliveries WHERE project_id = $1 AND id = $2`,
		projectID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrDeliveryNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get delivery: %w", err)
	}
	return d, nil
}

func (r *NotificationRepository) queryDeliveries(ctx context.Context, query string, args ...any) ([]*domain.NotificationDelivery, error) {
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query deliveries: %w", err)
	}
	defer rows.Close()

	var out []*domain.NotificationDelivery
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, fmt.Errorf("scan delivery: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (r *NotificationRepository) GetDeliveriesByNotificationID(ctx context.Context, projectID, notificationID string) ([]*domain.NotificationDelivery, error) {
	return r.queryDeliveries(ctx,
		`SELECT `+deliveryColumns+` FROM notification_deliveries
		 WHERE project_id = $1 AND notification_id = $2 ORDER BY created_at, id`,
		projectID, notificationID)
}

func (r *NotificationRepository) GetPendingDeliveriesByNotificationID(ctx context.Context, projectID, notificationID string) ([]*domain.NotificationDelivery, error) {
	return r.queryDeliveries(ctx,
		`SELECT `+deliveryColumns+` FROM notification_deliveries
		 WHERE project_id = $1 AND notification_id = $2 AND status = 'PENDING' ORDER BY created_at, id`,
		projectID, notificationID)
}

// ClaimDelivery takes ownership of a due delivery. It also marks attempts
// abandoned by a crashed worker (lease expired) as FAILED.
func (r *NotificationRepository) ClaimDelivery(ctx context.Context, projectID, deliveryID, token string, expectedRetryCycle int) (bool, error) {
	if token == "" {
		return false, errors.New("processing token is required")
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin claim: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	var attemptCount int
	err = tx.QueryRowContext(ctx, `
		UPDATE notification_deliveries
		SET status = 'PROCESSING', processing_started_at = NOW(), processing_token = $3, updated_at = NOW()
		WHERE project_id = $1 AND id = $2 AND retry_cycle = $4
		  AND (status = 'PENDING'
		       OR (status = 'RETRYING' AND next_retry_at <= NOW())
		       OR (status = 'PROCESSING' AND processing_started_at < NOW() - $5::INTERVAL))
		RETURNING attempt_count`,
		projectID, deliveryID, token, expectedRetryCycle, r.lease,
	).Scan(&attemptCount)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim delivery: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE notification_delivery_attempts
		SET status = 'FAILED', error_code = 'LEASE_EXPIRED',
		    error_message = 'Processing lease expired; attempt abandoned'
		WHERE project_id = $1 AND delivery_id = $2 AND status = 'PROCESSING' AND attempt_number <= $3`,
		projectID, deliveryID, attemptCount,
	); err != nil {
		return false, fmt.Errorf("abandon stale attempts: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit claim: %w", err)
	}
	return true, nil
}

func (r *NotificationRepository) CreateDeliveryAttempt(ctx context.Context, projectID, deliveryID, token string, attempt *domain.NotificationDeliveryAttempt) (int, error) {
	if token == "" || attempt == nil {
		return 0, errors.New("processing token and attempt are required")
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin attempt: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	var lifetime, cycle int
	err = tx.QueryRowContext(ctx, `
		SELECT attempt_count, retry_cycle FROM notification_deliveries
		WHERE project_id = $1 AND id = $2 AND status = 'PROCESSING' AND processing_token = $3
		FOR UPDATE`, projectID, deliveryID, token,
	).Scan(&lifetime, &cycle)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, domain.ErrDeliveryNotPending
	}
	if err != nil {
		return 0, fmt.Errorf("lock delivery: %w", err)
	}

	var inCycle int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM notification_delivery_attempts
		WHERE project_id = $1 AND delivery_id = $2 AND retry_cycle = $3`,
		projectID, deliveryID, cycle,
	).Scan(&inCycle); err != nil {
		return 0, fmt.Errorf("count cycle attempts: %w", err)
	}
	if inCycle >= r.maxAttemptsPerCycle {
		return 0, domain.ErrMaxRetriesExceeded
	}

	next := lifetime + 1
	if attempt.ID == "" {
		attempt.ID = uuid.NewString()
	}
	if attempt.AttemptedAt.IsZero() {
		attempt.AttemptedAt = time.Now().UTC()
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO notification_delivery_attempts
		  (id, project_id, delivery_id, attempt_number, retry_cycle, status,
		   provider_type, provider_config_id, provider_config_version, attempted_at)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), NULLIF($8, ''), NULLIF($9, 0), $10)`,
		attempt.ID, projectID, deliveryID, next, cycle, attempt.Status,
		attempt.ProviderType, attempt.ProviderConfigID, attempt.ProviderConfigVersion, attempt.AttemptedAt,
	); err != nil {
		return 0, fmt.Errorf("insert attempt: %w", err)
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE notification_deliveries SET attempt_count = $3, updated_at = NOW()
		WHERE project_id = $1 AND id = $2 AND status = 'PROCESSING' AND processing_token = $4`,
		projectID, deliveryID, next, token)
	if err != nil {
		return 0, fmt.Errorf("update attempt count: %w", err)
	}
	if err := requireOne(res, domain.ErrDeliveryNotPending); err != nil {
		return 0, err
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit attempt: %w", err)
	}

	attempt.ProjectID, attempt.DeliveryID = projectID, deliveryID
	attempt.AttemptNumber, attempt.RetryCycle, attempt.CycleAttemptNumber = next, cycle, inCycle+1
	return next, nil
}

var errOwnershipLost = errors.New("delivery not found or processing ownership lost")

func (r *NotificationRepository) FinishAttempt(ctx context.Context, projectID, deliveryID string, attemptNumber int, token, status, providerID, errorCode, errorMessage string) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE notification_delivery_attempts a
		SET status = $4, provider_id = NULLIF($5, ''), error_code = NULLIF($6, ''), error_message = NULLIF($7, '')
		FROM notification_deliveries d
		WHERE a.project_id = $1 AND a.delivery_id = $2 AND a.attempt_number = $3
		  AND d.project_id = a.project_id AND d.id = a.delivery_id
		  AND d.status = 'PROCESSING' AND d.processing_token = $8`,
		projectID, deliveryID, attemptNumber, status, providerID, errorCode, errorMessage, token)
	if err != nil {
		return fmt.Errorf("finish attempt: %w", err)
	}
	return requireOne(res, errOwnershipLost)
}

func (r *NotificationRepository) HeartbeatDelivery(ctx context.Context, projectID, deliveryID, token string, expectedRetryCycle int) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE notification_deliveries SET processing_started_at = NOW(), updated_at = NOW()
		WHERE project_id = $1 AND id = $2 AND status = 'PROCESSING' AND processing_token = $3 AND retry_cycle = $4`,
		projectID, deliveryID, token, expectedRetryCycle)
	if err != nil {
		return false, fmt.Errorf("heartbeat delivery: %w", err)
	}
	n, err := rowsAffected(res)
	return n > 0, err
}

func (r *NotificationRepository) UpdateDeliveryStatus(ctx context.Context, projectID, deliveryID, token string, status domain.DeliveryStatus) error {
	if !status.IsValid() {
		return fmt.Errorf("invalid delivery status %s", status)
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE notification_deliveries
		SET status = $4::TEXT,
		    sent_at = CASE WHEN $4::TEXT = 'ACCEPTED' THEN NOW() ELSE sent_at END,
		    processing_token = NULL, processing_started_at = NULL, updated_at = NOW()
		WHERE project_id = $1 AND id = $2 AND status = 'PROCESSING' AND processing_token = $3`,
		projectID, deliveryID, token, status)
	if err != nil {
		return fmt.Errorf("update delivery status: %w", err)
	}
	return requireOne(res, errOwnershipLost)
}

func (r *NotificationRepository) UpdateDeliveryProviderID(ctx context.Context, projectID, deliveryID, token, providerID string) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE notification_deliveries SET provider_id = $4, updated_at = NOW()
		WHERE project_id = $1 AND id = $2 AND status = 'PROCESSING' AND processing_token = $3`,
		projectID, deliveryID, token, providerID)
	if err != nil {
		return fmt.Errorf("update provider id: %w", err)
	}
	return requireOne(res, errOwnershipLost)
}

func (r *NotificationRepository) UpdateDeliveryRetry(ctx context.Context, projectID, deliveryID, token string, status domain.DeliveryStatus, nextRetryAt time.Time, reason string) error {
	if status != domain.DeliveryRetrying && status != domain.DeliveryFailed {
		return fmt.Errorf("invalid retry status %s", status)
	}
	var next any
	if status == domain.DeliveryRetrying {
		next = nextRetryAt.UTC()
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE notification_deliveries
		SET status = $4, next_retry_at = $5, failure_reason = $6,
		    processing_token = NULL, processing_started_at = NULL, updated_at = NOW()
		WHERE project_id = $1 AND id = $2 AND status = 'PROCESSING' AND processing_token = $3`,
		projectID, deliveryID, token, status, next, reason)
	if err != nil {
		return fmt.Errorf("update delivery retry: %w", err)
	}
	return requireOne(res, errOwnershipLost)
}

func (r *NotificationRepository) MarkDeliveryDeadLettered(ctx context.Context, projectID, deliveryID, token, reason string) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE notification_deliveries
		SET status = 'FAILED', failure_reason = $4, dead_lettered_at = NOW(), next_retry_at = NULL,
		    processing_token = NULL, processing_started_at = NULL, updated_at = NOW()
		WHERE project_id = $1 AND id = $2 AND status = 'PROCESSING' AND processing_token = $3
		  AND dead_lettered_at IS NULL`,
		projectID, deliveryID, token, reason)
	if err != nil {
		return fmt.Errorf("dead-letter delivery: %w", err)
	}
	return requireOne(res, errOwnershipLost)
}

func (r *NotificationRepository) GetDeliveryAttempts(ctx context.Context, projectID, deliveryID string) ([]*domain.NotificationDeliveryAttempt, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, project_id, delivery_id, attempt_number, retry_cycle, status,
		       COALESCE(provider_type, ''), COALESCE(provider_config_id, ''), COALESCE(provider_config_version, 0),
		       COALESCE(provider_id, ''), COALESCE(error_code, ''), COALESCE(error_message, ''), attempted_at
		FROM notification_delivery_attempts
		WHERE project_id = $1 AND delivery_id = $2
		ORDER BY attempt_number`, projectID, deliveryID)
	if err != nil {
		return nil, fmt.Errorf("get attempts: %w", err)
	}
	defer rows.Close()

	out := []*domain.NotificationDeliveryAttempt{}
	for rows.Next() {
		a := &domain.NotificationDeliveryAttempt{}
		if err := rows.Scan(&a.ID, &a.ProjectID, &a.DeliveryID, &a.AttemptNumber, &a.RetryCycle, &a.Status,
			&a.ProviderType, &a.ProviderConfigID, &a.ProviderConfigVersion,
			&a.ProviderID, &a.ErrorCode, &a.ErrorMessage, &a.AttemptedAt); err != nil {
			return nil, fmt.Errorf("scan attempt: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------- DLQ

func (r *NotificationRepository) GetDeadLetterDeliveries(ctx context.Context, projectID string, limit, offset int) ([]*domain.DeadLetterDelivery, error) {
	if limit <= 0 || limit > 101 || offset < 0 {
		return nil, domain.ErrInvalidPagination
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT d.project_id, d.id, d.user_id, d.notification_id, n.type, COALESCE(n.title, ''), d.channel,
		       d.recipient, d.status, COALESCE(d.failure_reason, ''), d.attempt_count,
		       d.dead_lettered_at, d.created_at, d.updated_at
		FROM notification_deliveries d
		JOIN notifications n ON n.project_id = d.project_id AND n.id = d.notification_id
		WHERE d.project_id = $1 AND d.dead_lettered_at IS NOT NULL
		ORDER BY d.dead_lettered_at DESC, d.id DESC
		LIMIT $2 OFFSET $3`, projectID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list dead letters: %w", err)
	}
	defer rows.Close()

	out := []*domain.DeadLetterDelivery{}
	for rows.Next() {
		d := &domain.DeadLetterDelivery{}
		if err := rows.Scan(&d.ProjectID, &d.DeliveryID, &d.UserID, &d.NotificationID, &d.NotificationType, &d.Title,
			&d.Channel, &d.Recipient, &d.Status, &d.FailureReason, &d.AttemptCount,
			&d.DeadLetteredAt, &d.CreatedAt, &d.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan dead letter: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (r *NotificationRepository) PrepareDeadLetterRetry(ctx context.Context, projectID, deliveryID, requestedBy string) (*domain.NotificationDelivery, int, error) {
	if deliveryID == "" || requestedBy == "" {
		return nil, 0, errors.New("delivery ID and requester are required")
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("begin DLQ retry: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	d, err := scanDelivery(tx.QueryRowContext(ctx, `
		UPDATE notification_deliveries
		SET status = 'PENDING', retry_cycle = retry_cycle + 1, dead_lettered_at = NULL, next_retry_at = NULL,
		    failure_reason = NULL, processing_token = NULL, processing_started_at = NULL, updated_at = NOW()
		WHERE project_id = $1 AND id = $2 AND status = 'FAILED' AND dead_lettered_at IS NOT NULL
		RETURNING `+deliveryColumns, projectID, deliveryID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, domain.ErrDeliveryNotDeadLettered
	}
	if err != nil {
		return nil, 0, fmt.Errorf("prepare DLQ retry: %w", err)
	}

	payload, err := json.Marshal(domain.DeliveryRetryEvent{
		ProjectID: projectID, DeliveryID: d.ID, NotificationID: d.NotificationID,
		RetryCycle: d.RetryCycle, RequestedBy: requestedBy, RequestedAt: time.Now().UTC(),
	})
	if err != nil {
		return nil, 0, err
	}

	if err := insertOutboxEvent(ctx, tx, &domain.NotificationOutboxEvent{
		ProjectID: projectID, EventType: domain.OutboxEventDeliveryRetryRequested,
		AggregateID: d.ID, Payload: payload,
	}); err != nil {
		return nil, 0, err
	}

	if err := tx.Commit(); err != nil {
		return nil, 0, fmt.Errorf("commit DLQ retry: %w", err)
	}
	return d, d.RetryCycle - 1, nil
}

// ----------------------------------------------------------- retry scheduler

// ScheduleDueDeliveryRetries locks due rows with SKIP LOCKED, so concurrent
// schedulers never schedule the same delivery twice. A failed event insert
// rolls the status changes back too.
func (r *NotificationRepository) ScheduleDueDeliveryRetries(ctx context.Context, limit int) (int, error) {
	if limit <= 0 {
		return 0, errors.New("limit must be positive")
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin retry scheduling: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	rows, err := tx.QueryContext(ctx, `
		WITH due AS (
			SELECT id FROM notification_deliveries
			WHERE status = 'RETRYING' AND next_retry_at <= NOW()
			ORDER BY next_retry_at, id
			LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE notification_deliveries d
		SET status = 'PENDING', next_retry_at = NULL,
		    processing_token = NULL, processing_started_at = NULL, updated_at = NOW()
		FROM due
		WHERE d.id = due.id
		RETURNING `+deliveryColumnsD, limit)
	if err != nil {
		return 0, fmt.Errorf("move due retries to pending: %w", err)
	}
	defer rows.Close()

	// Read everything first: the connection is busy until rows are drained.
	var due []*domain.NotificationDelivery
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return 0, fmt.Errorf("scan due retry: %w", err)
		}
		due = append(due, d)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate due retries: %w", err)
	}

	now := time.Now().UTC()
	for _, d := range due {
		// The retry cycle is unchanged: only manual DLQ retries start a new one.
		payload, err := json.Marshal(domain.DeliveryRetryDueEvent{
			ProjectID: d.ProjectID, DeliveryID: d.ID, NotificationID: d.NotificationID,
			RetryCycle: d.RetryCycle, AttemptCount: d.AttemptCount, ScheduledAt: now,
		})
		if err != nil {
			return 0, err
		}
		if err := insertOutboxEvent(ctx, tx, &domain.NotificationOutboxEvent{
			ProjectID: d.ProjectID, EventType: domain.OutboxEventDeliveryRetryDue,
			AggregateID: d.ID, Payload: payload,
		}); err != nil {
			return 0, fmt.Errorf("schedule retry of delivery %s: %w", d.ID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit retry scheduling: %w", err)
	}
	return len(due), nil
}

func (r *NotificationRepository) GetDueDeliveries(ctx context.Context, limit int) ([]*domain.DueDelivery, error) {
	if limit <= 0 {
		return nil, errors.New("limit must be positive")
	}

	rows, err := r.db.QueryContext(ctx, `
		SELECT `+deliveryColumnsD+`, n.priority
		FROM notification_deliveries d
		JOIN notifications n ON n.project_id = d.project_id AND n.id = d.notification_id
		WHERE d.status = 'PROCESSING' AND d.processing_started_at < NOW() - $2::INTERVAL
		ORDER BY d.processing_started_at, d.id
		LIMIT $1`, limit, r.lease)
	if err != nil {
		return nil, fmt.Errorf("get due deliveries: %w", err)
	}
	defer rows.Close()

	var out []*domain.DueDelivery
	for rows.Next() {
		var priority string
		d, err := scanDelivery(scanFunc(func(dest ...any) error { return rows.Scan(append(dest, &priority)...) }))
		if err != nil {
			return nil, fmt.Errorf("scan due delivery: %w", err)
		}
		out = append(out, &domain.DueDelivery{Delivery: d, Priority: domain.NotificationPriority(priority)})
	}
	return out, rows.Err()
}
