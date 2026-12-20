package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/geekgonecrazy/courier/store"
)

type calendarAccountStore struct{ db *sql.DB }

const calendarAccountCols = `id, user_id, label, url, username, password_enc,
	email, auth_type, google_link, enabled, syncing, last_sync_at,
	last_error, created_at,
	(SELECT COUNT(*) FROM calendars c WHERE c.account_id = calendar_accounts.id),
	(SELECT COUNT(*) FROM calendar_events e JOIN calendars c ON e.calendar_id = c.id
		WHERE c.account_id = calendar_accounts.id)`

func scanCalendarAccount(row scanner) (*store.CalendarAccount, error) {
	var (
		a                          store.CalendarAccount
		enabled, syncing, lastSync sql.NullInt64
		created                    int64
	)
	if err := row.Scan(&a.ID, &a.UserID, &a.Label, &a.URL, &a.Username, &a.PasswordEnc,
		&a.Email, &a.AuthType, &a.GoogleLink, &enabled, &syncing,
		&lastSync, &a.LastError, &created, &a.CalendarCount, &a.EventCount); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	a.Enabled = enabled.Int64 != 0
	a.Syncing = syncing.Int64 != 0
	if lastSync.Valid {
		t := time.Unix(lastSync.Int64, 0).UTC()
		a.LastSyncAt = &t
	}
	a.CreatedAt = time.Unix(created, 0).UTC()
	return &a, nil
}

func (s *calendarAccountStore) list(ctx context.Context, q string, args ...any) ([]*store.CalendarAccount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+calendarAccountCols+` FROM calendar_accounts `+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*store.CalendarAccount
	for rows.Next() {
		a, err := scanCalendarAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *calendarAccountStore) List(ctx context.Context, userID int64) ([]*store.CalendarAccount, error) {
	defer trackDBOp("select", "calendar_accounts", "List")()
	return s.list(ctx, `WHERE user_id = ? ORDER BY id`, userID)
}

func (s *calendarAccountStore) ListEnabled(ctx context.Context) ([]*store.CalendarAccount, error) {
	defer trackDBOp("select", "calendar_accounts", "ListEnabled")()
	return s.list(ctx, `WHERE enabled = 1 ORDER BY id`)
}

func (s *calendarAccountStore) Get(ctx context.Context, userID, id int64) (*store.CalendarAccount, error) {
	defer trackDBOp("select", "calendar_accounts", "Get")()
	return scanCalendarAccount(s.db.QueryRowContext(ctx,
		`SELECT `+calendarAccountCols+` FROM calendar_accounts WHERE id = ? AND user_id = ?`, id, userID))
}

func (s *calendarAccountStore) GetForSync(ctx context.Context, id int64) (*store.CalendarAccount, error) {
	defer trackDBOp("select", "calendar_accounts", "GetForSync")()
	return scanCalendarAccount(s.db.QueryRowContext(ctx,
		`SELECT `+calendarAccountCols+` FROM calendar_accounts WHERE id = ?`, id))
}

func (s *calendarAccountStore) Create(ctx context.Context, a *store.CalendarAccount) (int64, error) {
	defer trackDBOp("insert", "calendar_accounts", "Create")()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO calendar_accounts(user_id, label, url, username, password_enc,
			email, auth_type, google_link, enabled, syncing, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
		a.UserID, a.Label, a.URL, a.Username, a.PasswordEnc,
		a.Email, int32(a.AuthType), a.GoogleLink, a.Enabled, a.CreatedAt.Unix())
	if err != nil {
		return 0, fmt.Errorf("insert calendar_account: %w", err)
	}
	return res.LastInsertId()
}

func (s *calendarAccountStore) Update(ctx context.Context, userID, id int64, p store.CalendarAccountPatch) error {
	defer trackDBOp("update", "calendar_accounts", "Update")()
	var res sql.Result
	var err error
	if p.PasswordEnc != "" {
		res, err = s.db.ExecContext(ctx, `UPDATE calendar_accounts
			SET label = ?, url = ?, username = ?, enabled = ?, password_enc = ? WHERE id = ? AND user_id = ?`,
			p.Label, p.URL, p.Username, p.Enabled, p.PasswordEnc, id, userID)
	} else {
		res, err = s.db.ExecContext(ctx, `UPDATE calendar_accounts
			SET label = ?, url = ?, username = ?, enabled = ? WHERE id = ? AND user_id = ?`,
			p.Label, p.URL, p.Username, p.Enabled, id, userID)
	}
	if err != nil {
		return fmt.Errorf("update calendar_account: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *calendarAccountStore) Delete(ctx context.Context, userID, id int64) error {
	defer trackDBOp("delete", "calendar_accounts", "Delete")()
	res, err := s.db.ExecContext(ctx, `DELETE FROM calendar_accounts WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return fmt.Errorf("delete calendar_account: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *calendarAccountStore) RecordSync(ctx context.Context, id int64, at time.Time, errMsg string) error {
	defer trackDBOp("update", "calendar_accounts", "RecordSync")()
	_, err := s.db.ExecContext(ctx,
		`UPDATE calendar_accounts SET last_sync_at = ?, last_error = ?, syncing = 0 WHERE id = ?`,
		at.Unix(), errMsg, id)
	return err
}

func (s *calendarAccountStore) SetSyncing(ctx context.Context, id int64, syncing bool) error {
	defer trackDBOp("update", "calendar_accounts", "SetSyncing")()
	_, err := s.db.ExecContext(ctx,
		`UPDATE calendar_accounts SET syncing = ? WHERE id = ?`, boolInt(syncing), id)
	return err
}
