package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	domain "github.com/vishalyadav0987/notifykit/notification"
)

// OutboxRepository claims notification outbox events platform-wide
// (FOR UPDATE SKIP LOCKED + lease token). Each event carries project_id.
type OutboxRepository struct {
	db    *sql.DB
	lease string
}

var _ domain.NotificationOutboxRepository = (*OutboxRepository)(nil)

func NewOutboxRepository(db *sql.DB, opts Options) *OutboxRepository {
	return &OutboxRepository{db: db, lease: intervalParam(opts.WithDefaults().OutboxLease)}
}

func insertOutboxEvent(ctx context.Context, exec execer, e *domain.NotificationOutboxEvent) error {
	if e.ProjectID == "" || e.EventType == "" || e.AggregateID == "" || len(e.Payload) == 0 {
		return errors.New("outbox event needs project, type, aggregate and payload")
	}
	now := time.Now().UTC()
	if e.ID == "" {
		e.ID = uuid.NewString()
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = now
	}
	next := now
	if e.NextRetryAt != nil {
		next = e.NextRetryAt.UTC()
	}
	e.NextRetryAt, e.Status, e.Attempts, e.UpdatedAt = &next, domain.OutboxPending, 0, now

	if _, err := exec.ExecContext(ctx, `
		INSERT INTO notification_outbox_events
		  (id, project_id, event_type, aggregate_id, payload, status, attempts, next_retry_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5::jsonb, 'PENDING', 0, $6, $7, $8)`,
		e.ID, e.ProjectID, e.EventType, e.AggregateID, string(e.Payload), next, e.CreatedAt, e.UpdatedAt,
	); err != nil {
		return fmt.Errorf("insert outbox event: %w", err)
	}
	return nil
}

func (r *OutboxRepository) ClaimPending(ctx context.Context, limit int) ([]*domain.NotificationOutboxEvent, error) {
	if limit <= 0 {
		return nil, errors.New("claim limit must be positive")
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin outbox claim: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	rows, err := tx.QueryContext(ctx, `
		SELECT id, project_id, event_type, aggregate_id, payload, attempts, next_retry_at,
		       COALESCE(last_error, ''), created_at
		FROM notification_outbox_events
		WHERE (status = 'PENDING' AND next_retry_at <= NOW())
		   OR (status = 'PROCESSING' AND processing_started_at < NOW() - $2::INTERVAL)
		ORDER BY next_retry_at, created_at
		LIMIT $1
		FOR UPDATE SKIP LOCKED`, limit, r.lease)
	if err != nil {
		return nil, fmt.Errorf("select outbox events: %w", err)
	}

	var events []*domain.NotificationOutboxEvent
	for rows.Next() {
		e := &domain.NotificationOutboxEvent{}
		var next time.Time
		if err := rows.Scan(&e.ID, &e.ProjectID, &e.EventType, &e.AggregateID, &e.Payload, &e.Attempts,
			&next, &e.LastError, &e.CreatedAt); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan outbox event: %w", err)
		}
		e.NextRetryAt = &next
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	for _, e := range events {
		token := uuid.NewString()
		if err := tx.QueryRowContext(ctx, `
			UPDATE notification_outbox_events
			SET status = 'PROCESSING', processing_started_at = NOW(), processing_token = $2,
			    attempts = attempts + 1, updated_at = NOW()
			WHERE id = $1 RETURNING updated_at`, e.ID, token,
		).Scan(&e.UpdatedAt); err != nil {
			return nil, fmt.Errorf("claim outbox event %s: %w", e.ID, err)
		}
		e.Status, e.ProcessingToken = domain.OutboxProcessing, token
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit outbox claim: %w", err)
	}
	return events, nil
}

func (r *OutboxRepository) finish(ctx context.Context, query string, args ...any) error {
	res, err := r.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("update outbox event: %w", err)
	}
	return requireOne(res, domain.ErrOutboxLeaseLost)
}

// MarkProcessed finalises the event. Attempts are counted at claim time,
// so a worker that crashes mid-dispatch still uses up an attempt.
func (r *OutboxRepository) MarkProcessed(ctx context.Context, id, token string) error {
	return r.finish(ctx, `
		UPDATE notification_outbox_events
		SET status = 'PROCESSED', last_error = NULL, processed_at = NOW(),
		    processing_started_at = NULL, processing_token = NULL, updated_at = NOW()
		WHERE id = $1 AND status = 'PROCESSING' AND processing_token = $2`, id, token)
}

func (r *OutboxRepository) MarkFailed(ctx context.Context, id, token, reason string, next time.Time) error {
	return r.finish(ctx, `
		UPDATE notification_outbox_events
		SET status = 'PENDING', last_error = $3, next_retry_at = $4,
		    processing_started_at = NULL, processing_token = NULL, updated_at = NOW()
		WHERE id = $1 AND status = 'PROCESSING' AND processing_token = $2`, id, token, reason, next.UTC())
}

func (r *OutboxRepository) MarkDead(ctx context.Context, id, token, reason string) error {
	return r.finish(ctx, `
		UPDATE notification_outbox_events
		SET status = 'FAILED', last_error = $3,
		    processing_started_at = NULL, processing_token = NULL, updated_at = NOW()
		WHERE id = $1 AND status = 'PROCESSING' AND processing_token = $2`, id, token, reason)
}

func (r *OutboxRepository) Heartbeat(ctx context.Context, id, token string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE notification_outbox_events SET processing_started_at = NOW(), updated_at = NOW()
		WHERE id = $1 AND status = 'PROCESSING' AND processing_token = $2`, id, token)
	if err != nil {
		return false, fmt.Errorf("outbox heartbeat: %w", err)
	}
	n, err := rowsAffected(res)
	return n == 1, err
}
