package postgres

import (
	"context"
	"database/sql"
	"time"
)

// StatsRepository: read-only aggregates for the operator dashboard.
// Every query is scoped to one project.
type StatsRepository struct {
	db *sql.DB
}

func NewStatsRepository(db *sql.DB) *StatsRepository { return &StatsRepository{db: db} }

type StatusCount struct {
	Channel string `json:"channel"`
	Status  string `json:"status"`
	Count   int    `json:"count"`
}

type HourBucket struct {
	Hour   time.Time `json:"hour"`
	Total  int       `json:"total"`
	Failed int       `json:"failed"`
}

type ErrorCount struct {
	ProviderType string `json:"provider_type"`
	ErrorCode    string `json:"error_code"`
	Count        int    `json:"count"`
}

type Overview struct {
	Since              time.Time     `json:"since"`
	Notifications      int           `json:"notifications"`
	Deliveries         []StatusCount `json:"deliveries"`
	Hourly             []HourBucket  `json:"hourly"`
	Errors             []ErrorCount  `json:"errors"`
	DeadLettered       int           `json:"dead_lettered"`
	OutboxPending      int           `json:"outbox_pending"`
	OutboxFailed       int           `json:"outbox_failed"`
	OutboxLagSeconds   float64       `json:"outbox_lag_seconds"`
	LastNotificationAt *time.Time    `json:"last_notification_at"`
}

// Overview aggregates one project's activity since `since`.
func (r *StatsRepository) Overview(ctx context.Context, projectID string, since time.Time) (*Overview, error) {
	o := &Overview{Since: since, Deliveries: []StatusCount{}, Hourly: []HourBucket{}, Errors: []ErrorCount{}}

	var last sql.NullTime
	if err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FILTER (WHERE created_at >= $2), MAX(created_at)
		FROM notifications WHERE project_id = $1`, projectID, since).Scan(&o.Notifications, &last); err != nil {
		return nil, err
	}
	o.LastNotificationAt = nullTime(last)

	rows, err := r.db.QueryContext(ctx, `
		SELECT channel, status, COUNT(*) FROM notification_deliveries
		WHERE project_id = $1 AND created_at >= $2
		GROUP BY 1, 2 ORDER BY 1, 2`, projectID, since)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c StatusCount
		if err := rows.Scan(&c.Channel, &c.Status, &c.Count); err != nil {
			rows.Close()
			return nil, err
		}
		o.Deliveries = append(o.Deliveries, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = r.db.QueryContext(ctx, `
		SELECT date_trunc('hour', created_at) AS h, COUNT(*),
		       COUNT(*) FILTER (WHERE status IN ('FAILED', 'UNKNOWN') OR dead_lettered_at IS NOT NULL)
		FROM notification_deliveries
		WHERE project_id = $1 AND created_at >= $2
		GROUP BY 1 ORDER BY 1`, projectID, since)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var b HourBucket
		if err := rows.Scan(&b.Hour, &b.Total, &b.Failed); err != nil {
			rows.Close()
			return nil, err
		}
		o.Hourly = append(o.Hourly, b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = r.db.QueryContext(ctx, `
		SELECT COALESCE(provider_type, ''), COALESCE(error_code, ''), COUNT(*)
		FROM notification_delivery_attempts
		WHERE project_id = $1 AND status = 'FAILED' AND attempted_at >= $2
		GROUP BY 1, 2 ORDER BY 3 DESC LIMIT 20`, projectID, since)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var e ErrorCount
		if err := rows.Scan(&e.ProviderType, &e.ErrorCode, &e.Count); err != nil {
			rows.Close()
			return nil, err
		}
		o.Errors = append(o.Errors, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM notification_deliveries
		WHERE project_id = $1 AND dead_lettered_at IS NOT NULL`, projectID).Scan(&o.DeadLettered); err != nil {
		return nil, err
	}

	var lag sql.NullFloat64
	if err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FILTER (WHERE status = 'PENDING'),
		       COUNT(*) FILTER (WHERE status = 'FAILED'),
		       EXTRACT(EPOCH FROM NOW() - MIN(next_retry_at) FILTER (WHERE status = 'PENDING' AND next_retry_at <= NOW()))
		FROM notification_outbox_events WHERE project_id = $1`, projectID).Scan(&o.OutboxPending, &o.OutboxFailed, &lag); err != nil {
		return nil, err
	}
	if lag.Valid {
		o.OutboxLagSeconds = lag.Float64
	}
	return o, nil
}
