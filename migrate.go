package notifykit

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"

	"github.com/vishalyadav0987/notifykit/migrations"
	"github.com/vishalyadav0987/notifykit/notiflog"
)

// MigrationsTable tracks NotifyKit's schema version.
const MigrationsTable = "notifykit_schema_migrations"

// advisoryLockKey serialises migrations across replicas (crc32("notifykit")).
const advisoryLockKey int64 = 0x6e6f7469

type migration struct {
	version  int
	name     string
	up, down string
}

// Migrate applies every pending migration to NotifyKit's central
// database. Run it as a one-off deployment step (`notifykit migrate`). A
// PostgreSQL advisory lock still makes concurrent runs safe: a
// PostgreSQL advisory lock lets one apply and the others wait, then see
// nothing pending. Each migration runs in its own transaction together
// with its version row.

func Migrate(ctx context.Context, db *sql.DB) error {
	all, err := loadMigrations()
	if err != nil {
		return err
	}

	return withMigrationLock(ctx, db, func(conn *sql.Conn) error {
		applied, err := appliedVersions(ctx, conn)
		if err != nil {
			return err
		}

		for _, m := range all {
			if sum, ok := applied[m.version]; ok {
				if sum != checksum(m.up) {
					return fmt.Errorf("notifykit migration %d (%s) was modified after it was applied", m.version, m.name)
				}
				continue
			}

			if err := execInTx(ctx, conn, m.up,
				`INSERT INTO `+MigrationsTable+` (version, name, checksum) VALUES ($1, $2, $3)`,
				m.version, m.name, checksum(m.up),
			); err != nil {
				return fmt.Errorf("apply notifykit migration %d (%s): %w", m.version, m.name, err)
			}

			notiflog.L().Info("migration.applied", "version", m.version, "name", m.name)
		}

		return nil
	})
}

// MigrateDown rolls back the last `steps` applied migrations. Intended for
// development; it drops notification tables and their data.
func MigrateDown(ctx context.Context, db *sql.DB, steps int) error {
	if steps <= 0 {
		return fmt.Errorf("steps must be positive")
	}

	all, err := loadMigrations()
	if err != nil {
		return err
	}

	byVersion := make(map[int]migration, len(all))
	for _, m := range all {
		byVersion[m.version] = m
	}

	return withMigrationLock(ctx, db, func(conn *sql.Conn) error {
		applied, err := appliedVersions(ctx, conn)
		if err != nil {
			return err
		}

		versions := make([]int, 0, len(applied))
		for v := range applied {
			versions = append(versions, v)
		}
		sort.Sort(sort.Reverse(sort.IntSlice(versions)))

		for i := 0; i < steps && i < len(versions); i++ {
			m, ok := byVersion[versions[i]]
			if !ok {
				return fmt.Errorf("no down migration for version %d", versions[i])
			}

			if err := execInTx(ctx, conn, m.down,
				`DELETE FROM `+MigrationsTable+` WHERE version = $1`, m.version,
			); err != nil {
				return fmt.Errorf("revert notifykit migration %d: %w", m.version, err)
			}

			notiflog.L().Info("migration.reverted", "version", m.version, "name", m.name)
		}

		return nil
	})
}

func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		return nil, fmt.Errorf("read embedded migrations: %w", err)
	}

	byVersion := map[int]*migration{}

	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".sql") {
			continue
		}

		// 000001_create_notification_core.up.sql
		head, rest, ok := strings.Cut(name, "_")
		if !ok {
			return nil, fmt.Errorf("bad migration file name %q", name)
		}
		version, err := strconv.Atoi(head)
		if err != nil {
			return nil, fmt.Errorf("bad migration version in %q", name)
		}

		body, err := fs.ReadFile(migrations.FS, name)
		if err != nil {
			return nil, err
		}

		m := byVersion[version]
		if m == nil {
			m = &migration{version: version}
			byVersion[version] = m
		}

		switch {
		case strings.HasSuffix(rest, ".up.sql"):
			m.name = strings.TrimSuffix(rest, ".up.sql")
			m.up = string(body)
		case strings.HasSuffix(rest, ".down.sql"):
			m.down = string(body)
		default:
			return nil, fmt.Errorf("migration %q must end in .up.sql or .down.sql", name)
		}
	}

	out := make([]migration, 0, len(byVersion))
	for _, m := range byVersion {
		if m.up == "" || m.down == "" {
			return nil, fmt.Errorf("migration %d needs both up and down files", m.version)
		}
		out = append(out, *m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })

	return out, nil
}

func withMigrationLock(ctx context.Context, db *sql.DB, fn func(*sql.Conn) error) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration connection: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, advisoryLockKey); err != nil {
		return fmt.Errorf("acquire migration lock: %w", err)
	}
	defer conn.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, advisoryLockKey) //nolint:errcheck

	if _, err := conn.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS `+MigrationsTable+` (
			version     INTEGER PRIMARY KEY,
			name        TEXT        NOT NULL,
			checksum    TEXT        NOT NULL,
			applied_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`); err != nil {
		return fmt.Errorf("create %s: %w", MigrationsTable, err)
	}

	return fn(conn)
}

func appliedVersions(ctx context.Context, conn *sql.Conn) (map[int]string, error) {
	rows, err := conn.QueryContext(ctx, `SELECT version, checksum FROM `+MigrationsTable)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", MigrationsTable, err)
	}
	defer rows.Close()

	applied := map[int]string{}
	for rows.Next() {
		var v int
		var sum string
		if err := rows.Scan(&v, &sum); err != nil {
			return nil, err
		}
		applied[v] = sum
	}

	return applied, rows.Err()
}

func execInTx(ctx context.Context, conn *sql.Conn, script, record string, args ...any) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck

	if _, err := tx.ExecContext(ctx, script); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, record, args...); err != nil {
		return err
	}

	return tx.Commit()
}

func checksum(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
