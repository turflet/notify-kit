// Package postgres implements the NotifyKit repositories on PostgreSQL.
//
// Tenant rule: every tenant-owned query filters by project_id, and every
// lookup is by (project_id, id). A row of another project is reported as
// not found. Works with any database/sql driver (pgx/stdlib, lib/pq).
package postgres

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Options holds repository tunables.
type Options struct {
	MaxAttemptsPerCycle int           // default 5
	DeliveryLease       time.Duration // default 5m
	OutboxLease         time.Duration // default 5m
}

// WithDefaults fills zero fields.
func (o Options) WithDefaults() Options {
	if o.MaxAttemptsPerCycle <= 0 {
		o.MaxAttemptsPerCycle = 5
	}
	if o.DeliveryLease <= 0 {
		o.DeliveryLease = 5 * time.Minute
	}
	if o.OutboxLease <= 0 {
		o.OutboxLease = 5 * time.Minute
	}
	return o
}

func intervalParam(d time.Duration) string {
	return fmt.Sprintf("%d milliseconds", d.Milliseconds())
}

type rowScanner interface {
	Scan(dest ...any) error
}

type scanFunc func(dest ...any) error

func (f scanFunc) Scan(dest ...any) error { return f(dest...) }

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func rowsAffected(res sql.Result) (int64, error) {
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("rows affected: %w", err)
	}
	return n, nil
}

// requireOne returns notFound when a guarded update touched no row.
func requireOne(res sql.Result, notFound error) error {
	n, err := rowsAffected(res)
	if err != nil {
		return err
	}
	if n != 1 {
		return notFound
	}
	return nil
}

func jsonParam(v any, empty string) (string, error) {
	if v == nil {
		return empty, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	if string(b) == "null" {
		return empty, nil
	}
	return string(b), nil
}

func nullTime(t sql.NullTime) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time
	return &v
}

// textArray binds []string as a PostgreSQL text[] literal (driver-agnostic).
// Pair it with an explicit ::text[] cast in SQL.
type textArray []string

func (a textArray) Value() (driver.Value, error) {
	var b strings.Builder
	b.WriteByte('{')
	for i, v := range a {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('"')
		for _, r := range v {
			if r == '"' || r == '\\' {
				b.WriteByte('\\')
			}
			b.WriteRune(r)
		}
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String(), nil
}

// parseTextArray decodes a text[] scanned as string ({a,"b c"}).
func parseTextArray(s string) []string {
	s = strings.TrimSpace(s)
	if len(s) < 2 || s == "{}" {
		return nil
	}
	s = s[1 : len(s)-1]

	var out []string
	var cur strings.Builder
	inQuotes, escaped := false, false

	for _, r := range s {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
		case r == '\\':
			escaped = true
		case r == '"':
			inQuotes = !inQuotes
		case r == ',' && !inQuotes:
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	return append(out, cur.String())
}
