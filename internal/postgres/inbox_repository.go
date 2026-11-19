package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	domain "github.com/vishalyadav0987/notifykit/notification"
)

// InboxRepository: one user's inbox inside one project. Scheduled
// notifications are hidden until their time.
type InboxRepository struct{ db *sql.DB }

var _ domain.InboxRepository = (*InboxRepository)(nil)

func NewInboxRepository(db *sql.DB) *InboxRepository { return &InboxRepository{db: db} }

const inboxSelect = `
	SELECT un.project_id, un.user_id, n.id, n.type, COALESCE(n.title, ''), COALESCE(n.body, ''),
	       n.priority, n.metadata, un.read_at, un.created_at
	FROM user_notifications un
	JOIN notifications n ON n.project_id = un.project_id AND n.id = un.notification_id
	WHERE un.project_id = $1 AND un.user_id = $2
	  AND (n.scheduled_at IS NULL OR n.scheduled_at <= NOW())`

func scanInboxItem(row rowScanner) (*domain.InboxItem, error) {
	var (
		it            domain.InboxItem
		typ, priority string
		meta          []byte
		readAt        sql.NullTime
	)
	if err := row.Scan(&it.ProjectID, &it.UserID, &it.NotificationID, &typ, &it.Title, &it.Body,
		&priority, &meta, &readAt, &it.CreatedAt); err != nil {
		return nil, err
	}
	it.Type, it.Priority, it.ReadAt = domain.NotificationType(typ), domain.NotificationPriority(priority), nullTime(readAt)
	if len(meta) > 0 {
		if err := json.Unmarshal(meta, &it.Metadata); err != nil {
			return nil, fmt.Errorf("decode metadata: %w", err)
		}
	}
	return &it, nil
}

func (r *InboxRepository) ListForUser(ctx context.Context, projectID, userID string, limit int, after *domain.InboxCursor) ([]*domain.InboxItem, error) {
	if limit <= 0 {
		return nil, domain.ErrInvalidPagination
	}
	query, args := inboxSelect, []any{projectID, userID, limit}
	if after != nil {
		query += ` AND (un.created_at, un.notification_id) < ($4, $5)`
		args = append(args, after.CreatedAt, after.NotificationID)
	}
	query += ` ORDER BY un.created_at DESC, un.notification_id DESC LIMIT $3`

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list inbox: %w", err)
	}
	defer rows.Close()

	items := make([]*domain.InboxItem, 0, limit)
	for rows.Next() {
		it, err := scanInboxItem(rows)
		if err != nil {
			return nil, fmt.Errorf("scan inbox item: %w", err)
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

func (r *InboxRepository) GetForUser(ctx context.Context, projectID, userID, notificationID string) (*domain.InboxItem, error) {
	it, err := scanInboxItem(r.db.QueryRowContext(ctx, inboxSelect+` AND un.notification_id = $3`, projectID, userID, notificationID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrInboxItemNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get inbox item: %w", err)
	}
	return it, nil
}

func (r *InboxRepository) MarkRead(ctx context.Context, projectID, userID, notificationID string) (time.Time, error) {
	var readAt time.Time
	err := r.db.QueryRowContext(ctx, `
		UPDATE user_notifications un SET read_at = COALESCE(un.read_at, NOW())
		FROM notifications n
		WHERE un.project_id = $1 AND un.user_id = $2 AND un.notification_id = $3
		  AND n.project_id = un.project_id AND n.id = un.notification_id
		  AND (n.scheduled_at IS NULL OR n.scheduled_at <= NOW())
		RETURNING un.read_at`, projectID, userID, notificationID).Scan(&readAt)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, domain.ErrInboxItemNotFound
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("mark read: %w", err)
	}
	return readAt, nil
}

func (r *InboxRepository) MarkAllRead(ctx context.Context, projectID, userID string) (int64, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE user_notifications un SET read_at = NOW()
		FROM notifications n
		WHERE un.project_id = $1 AND un.user_id = $2 AND un.read_at IS NULL
		  AND n.project_id = un.project_id AND n.id = un.notification_id
		  AND (n.scheduled_at IS NULL OR n.scheduled_at <= NOW())`, projectID, userID)
	if err != nil {
		return 0, fmt.Errorf("mark all read: %w", err)
	}
	return rowsAffected(res)
}

func (r *InboxRepository) CountUnread(ctx context.Context, projectID, userID string) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM user_notifications un
		JOIN notifications n ON n.project_id = un.project_id AND n.id = un.notification_id
		WHERE un.project_id = $1 AND un.user_id = $2 AND un.read_at IS NULL
		  AND (n.scheduled_at IS NULL OR n.scheduled_at <= NOW())`, projectID, userID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count unread: %w", err)
	}
	return n, nil
}
