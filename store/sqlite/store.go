// Package sqlite provides a sqlite-backed implementation of store.Store.
//
// Uses modernc.org/sqlite (pure Go) so no CGO is needed.
package sqlite

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/geekgonecrazy/courier/core/metrics"
	"github.com/geekgonecrazy/courier/store"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

type Store struct {
	db *sql.DB
}

// Open opens (and creates if needed) the SQLite DB at the given path,
// applies any pending migrations, and returns a ready Store.
//
// The database holds encrypted account passwords and the whole mail cache,
// so the file (and the directory containing it) are created owner-only. SQLite
// gives the WAL and journal files the same permissions as the main file.
func Open(path string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("ensure db dir: %w", err)
		}
	}
	if err := ensureOwnerOnly(path); err != nil {
		return nil, err
	}

	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// SQLite + WAL allows many concurrent readers and one writer. We keep a
	// modest pool — write contention is resolved by busy_timeout (set in DSN).
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}
	// Whatever the umask produced, tighten the file to owner-only.
	if err := os.Chmod(path, 0o600); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("chmod db: %w", err)
	}

	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// ensureOwnerOnly creates the database file up front with 0600 so it never
// exists with wider permissions, whatever the process umask is.
func ensureOwnerOnly(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("create db file: %w", err)
	}
	return f.Close()
}

func (s *Store) Close() error { return s.db.Close() }

// DB exposes the underlying connection pool (health checks, diagnostics).
func (s *Store) DB() *sql.DB { return s.db }

// Ping verifies the database is reachable. Used for readiness probes.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// trackDBOp records the operation count + duration for a database call.
//
// Usage: defer trackDBOp("select", "users", "GetByID")()
func trackDBOp(operation, table, method string) func() {
	start := time.Now()
	return func() {
		metrics.DBOperationsTotal.WithLabelValues(operation, table).Inc()
		metrics.DBOperationDuration.WithLabelValues(operation, method).Observe(time.Since(start).Seconds())
	}
}

func (s *Store) Users() store.UserStore                 { return &userStore{db: s.db} }
func (s *Store) RefreshTokens() store.RefreshTokenStore { return &refreshTokenStore{db: s.db} }
func (s *Store) OAuthClients() store.OAuthClientStore   { return &oauthClientStore{db: s.db} }
func (s *Store) OAuthCodes() store.OAuthCodeStore       { return &oauthCodeStore{db: s.db} }
func (s *Store) MailAccounts() store.MailAccountStore   { return &mailAccountStore{db: s.db} }
func (s *Store) MailFolders() store.MailFolderStore     { return &mailFolderStore{db: s.db} }
func (s *Store) MailMessages() store.MailMessageStore   { return &mailMessageStore{db: s.db} }
func (s *Store) MailUnsubscribes() store.MailUnsubscribeStore {
	return &mailUnsubscribeStore{db: s.db}
}
func (s *Store) CalendarAccounts() store.CalendarAccountStore {
	return &calendarAccountStore{db: s.db}
}
func (s *Store) Calendars() store.CalendarStore { return &calendarStore{db: s.db} }
func (s *Store) CalendarEvents() store.CalendarEventStore {
	return &calendarEventStore{db: s.db}
}
func (s *Store) Google() store.GoogleStore { return &googleStore{db: s.db} }

func (s *Store) migrate() error {
	ctx := context.Background()
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		filename TEXT PRIMARY KEY,
		applied_at INTEGER NOT NULL
	)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		return fmt.Errorf("read migrations: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)

	for _, name := range names {
		var exists int
		if err := s.db.QueryRowContext(ctx,
			`SELECT 1 FROM schema_migrations WHERE filename = ?`, name).Scan(&exists); err == nil {
			continue
		}

		body, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			return fmt.Errorf("read migration %s: %w", name, err)
		}

		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin tx for %s: %w", name, err)
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("apply %s: %w", name, err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO schema_migrations(filename, applied_at) VALUES(?, strftime('%s','now'))`, name); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record %s: %w", name, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit %s: %w", name, err)
		}
	}
	return nil
}

// withTx runs fn in a transaction, rolling back on error.
func withTx(db *sql.DB, ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	// modernc.org/sqlite surfaces UNIQUE constraint failures in the message.
	return strings.Contains(err.Error(), "UNIQUE constraint failed")
}
