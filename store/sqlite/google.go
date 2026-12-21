package sqlite

// The store side of "Sign in with Google" (core/google): pending sign-ins
// between Start and callback, and the account pair a completed sign-in
// creates or updates.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/geekgonecrazy/courier/store"
)

type googleStore struct{ db *sql.DB }

func (s *googleStore) CreateSignIn(ctx context.Context, g *store.GoogleSignIn) error {
	defer trackDBOp("insert", "google_signins", "CreateSignIn")()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO google_signins(state_hash, user_id, verifier, redirect_uri, created_at, expires_at)
		VALUES(?, ?, ?, ?, ?, ?)`,
		g.StateHash, g.UserID, g.Verifier, g.RedirectURI, g.CreatedAt.Unix(), g.ExpiresAt.Unix())
	if err != nil {
		return fmt.Errorf("insert google_signin: %w", err)
	}
	return nil
}

// ConsumeSignIn deletes the pending sign-in and returns it in one
// statement, so two callbacks racing for the same state cannot both
// complete the sign-in. An expired sign-in is consumed as well: its state
// cannot be used any more either way.
func (s *googleStore) ConsumeSignIn(ctx context.Context, stateHash string, now time.Time) (*store.GoogleSignIn, error) {
	defer trackDBOp("delete", "google_signins", "ConsumeSignIn")()
	var (
		g                store.GoogleSignIn
		created, expires int64
	)
	err := s.db.QueryRowContext(ctx, `
		DELETE FROM google_signins WHERE state_hash = ?
		RETURNING user_id, verifier, redirect_uri, created_at, expires_at`,
		stateHash).Scan(&g.UserID, &g.Verifier, &g.RedirectURI, &created, &expires)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, fmt.Errorf("consume google_signin: %w", err)
	}
	g.StateHash = stateHash
	g.CreatedAt = time.Unix(created, 0).UTC()
	g.ExpiresAt = time.Unix(expires, 0).UTC()
	if now.After(g.ExpiresAt) {
		return nil, store.ErrNotFound
	}
	return &g, nil
}

func (s *googleStore) Pair(ctx context.Context, userID int64, link string) (*store.MailAccount, *store.CalendarAccount, error) {
	defer trackDBOp("select", "google", "Pair")()
	mail, err := scanMailAccount(s.db.QueryRowContext(ctx,
		`SELECT `+mailAccountCols+` FROM mail_accounts
		 WHERE user_id = ? AND google_link = ? ORDER BY id LIMIT 1`, userID, link))
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, nil, fmt.Errorf("look up paired mail account: %w", err)
	}
	if errors.Is(err, store.ErrNotFound) {
		mail = nil
	}
	cal, err := scanCalendarAccount(s.db.QueryRowContext(ctx,
		`SELECT `+calendarAccountCols+` FROM calendar_accounts
		 WHERE user_id = ? AND google_link = ? ORDER BY id LIMIT 1`, userID, link))
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, nil, fmt.Errorf("look up paired calendar account: %w", err)
	}
	if errors.Is(err, store.ErrNotFound) {
		cal = nil
	}
	return mail, cal, nil
}

// ConnectAccount upserts the two rows of a Google account, matched by the
// user and the Google account (the google_link columns): signing in again
// keeps the row ids and with them the cached folders, messages, calendars
// and events, while the connection settings and the refresh token are
// replaced.
//
// Each half is one INSERT ... ON CONFLICT DO UPDATE statement: sign-ins
// arrive as concurrent requests, and SQLite does not retry a write that
// upgrades a transaction which read first, so no statement reads before it
// writes.
func (s *googleStore) ConnectAccount(ctx context.Context, a *store.GoogleAccount) (int64, int64, error) {
	defer trackDBOp("update", "google", "ConnectAccount")()
	link := store.GoogleLink(a.UserID, a.Email)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("begin connect account: %w", err)
	}
	defer tx.Rollback()

	mailID, err := upsertGoogleMailAccount(ctx, tx, a, link)
	if err != nil {
		return 0, 0, err
	}
	calID, err := upsertGoogleCalendarAccount(ctx, tx, a, link)
	if err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("commit connect account: %w", err)
	}
	return mailID, calID, nil
}

func upsertGoogleMailAccount(ctx context.Context, tx *sql.Tx, a *store.GoogleAccount, link string) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `
		INSERT INTO mail_accounts(user_id, label, imap_host, imap_port, tls_mode, username, password_enc,
			email, auth_type, google_link, enabled, initial_sync_done, syncing, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0, ?)
		ON CONFLICT(user_id, google_link) WHERE google_link != '' DO UPDATE SET
			label = excluded.label, imap_host = excluded.imap_host, imap_port = excluded.imap_port,
			tls_mode = excluded.tls_mode, username = excluded.username, password_enc = excluded.password_enc,
			email = excluded.email, auth_type = excluded.auth_type, enabled = excluded.enabled
		RETURNING id`,
		a.UserID, a.Email, a.MailHost, a.MailPort, a.MailTLSMode, a.Email, a.TokenEnc,
		a.Email, int32(store.AuthTypeGoogle), link, a.Enabled, a.CreatedAt.Unix()).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("upsert google mail account: %w", err)
	}
	return id, nil
}

func upsertGoogleCalendarAccount(ctx context.Context, tx *sql.Tx, a *store.GoogleAccount, link string) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `
		INSERT INTO calendar_accounts(user_id, label, url, username, password_enc,
			email, auth_type, google_link, enabled, syncing, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)
		ON CONFLICT(user_id, google_link) WHERE google_link != '' DO UPDATE SET
			label = excluded.label, url = excluded.url, username = excluded.username,
			password_enc = excluded.password_enc, email = excluded.email,
			auth_type = excluded.auth_type, enabled = excluded.enabled
		RETURNING id`,
		a.UserID, a.Email, a.CalURL, a.Email, a.TokenEnc,
		a.Email, int32(store.AuthTypeGoogle), link, a.Enabled, a.CreatedAt.Unix()).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("upsert google calendar account: %w", err)
	}
	return id, nil
}

func (s *googleStore) DeleteExpiredSignIns(ctx context.Context, before time.Time) (int64, error) {
	defer trackDBOp("delete", "google_signins", "DeleteExpiredSignIns")()
	res, err := s.db.ExecContext(ctx, `DELETE FROM google_signins WHERE expires_at < ?`, before.Unix())
	if err != nil {
		return 0, fmt.Errorf("delete expired google_signins: %w", err)
	}
	return res.RowsAffected()
}
