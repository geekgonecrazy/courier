package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/geekgonecrazy/courier/store"
)

type mailAccountStore struct{ db *sql.DB }

const mailAccountCols = `id, user_id, label, imap_host, imap_port, tls_mode,
	smtp_host, smtp_port, smtp_tls_mode, display_name, send_as_addresses, username, password_enc,
	email, auth_type, google_link, enabled,
	initial_sync_done, syncing, last_sync_at, last_error, created_at,
	(SELECT COUNT(*) FROM mail_folders f WHERE f.account_id = mail_accounts.id AND f.present = 1),
	(SELECT COUNT(*) FROM mail_messages m JOIN mail_folders f ON m.folder_id = f.id
		WHERE f.account_id = mail_accounts.id AND m.present = 1)`

// marshalStrings stores a list of strings as a JSON array (never NULL).
func marshalStrings(list []string) string {
	if len(list) == 0 {
		return "[]"
	}
	b, err := json.Marshal(list)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// decodeStrings reads a JSON array of strings; anything else is empty.
func decodeStrings(s string) []string {
	if s == "" || s == "null" {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil
	}
	return out
}

func scanMailAccount(row interface{ Scan(...any) error }) (*store.MailAccount, error) {
	var (
		a                                   store.MailAccount
		enabled, initial, syncing, lastSync sql.NullInt64
		created                             int64
	)
	var sendAs string
	if err := row.Scan(&a.ID, &a.UserID, &a.Label, &a.Host, &a.Port, &a.TLSMode,
		&a.SMTPHost, &a.SMTPPort, &a.SMTPTLSMode, &a.DisplayName, &sendAs, &a.Username, &a.PasswordEnc,
		&a.Email, &a.AuthType, &a.GoogleLink, &enabled, &initial, &syncing, &lastSync, &a.LastError, &created,
		&a.FolderCount, &a.MessageCount); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	a.SendAsAddresses = decodeStrings(sendAs)
	a.Enabled = enabled.Int64 != 0
	a.InitialSyncDone = initial.Int64 != 0
	a.Syncing = syncing.Int64 != 0
	if lastSync.Valid {
		t := time.Unix(lastSync.Int64, 0).UTC()
		a.LastSyncAt = &t
	}
	a.CreatedAt = time.Unix(created, 0).UTC()
	return &a, nil
}

func (s *mailAccountStore) List(ctx context.Context, userID int64) ([]*store.MailAccount, error) {
	defer trackDBOp("select", "mail_accounts", "List")()
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+mailAccountCols+` FROM mail_accounts WHERE user_id = ? ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*store.MailAccount
	for rows.Next() {
		a, err := scanMailAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *mailAccountStore) ListEnabled(ctx context.Context) ([]*store.MailAccount, error) {
	defer trackDBOp("select", "mail_accounts", "ListEnabled")()
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+mailAccountCols+` FROM mail_accounts WHERE enabled = 1 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*store.MailAccount
	for rows.Next() {
		a, err := scanMailAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *mailAccountStore) Get(ctx context.Context, userID, id int64) (*store.MailAccount, error) {
	defer trackDBOp("select", "mail_accounts", "Get")()
	row := s.db.QueryRowContext(ctx,
		`SELECT `+mailAccountCols+` FROM mail_accounts WHERE id = ? AND user_id = ?`, id, userID)
	return scanMailAccount(row)
}

func (s *mailAccountStore) GetForSync(ctx context.Context, id int64) (*store.MailAccount, error) {
	defer trackDBOp("select", "mail_accounts", "GetForSync")()
	row := s.db.QueryRowContext(ctx,
		`SELECT `+mailAccountCols+` FROM mail_accounts WHERE id = ?`, id)
	return scanMailAccount(row)
}

func (s *mailAccountStore) Create(ctx context.Context, a *store.MailAccount) (int64, error) {
	defer trackDBOp("insert", "mail_accounts", "Create")()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO mail_accounts(user_id, label, imap_host, imap_port, tls_mode,
			smtp_host, smtp_port, smtp_tls_mode, display_name, send_as_addresses, username, password_enc,
			email, auth_type, google_link, enabled, initial_sync_done, syncing, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0, ?)`,
		a.UserID, a.Label, a.Host, a.Port, a.TLSMode,
		a.SMTPHost, a.SMTPPort, a.SMTPTLSMode, a.DisplayName, marshalStrings(a.SendAsAddresses),
		a.Username, a.PasswordEnc,
		a.Email, int32(a.AuthType), a.GoogleLink, a.Enabled, a.CreatedAt.Unix())
	if err != nil {
		return 0, fmt.Errorf("insert mail_account: %w", err)
	}
	return res.LastInsertId()
}

func (s *mailAccountStore) Update(ctx context.Context, userID, id int64, p store.MailAccountPatch) error {
	defer trackDBOp("update", "mail_accounts", "Update")()
	var res sql.Result
	var err error
	if p.PasswordEnc != "" {
		res, err = s.db.ExecContext(ctx, `
			UPDATE mail_accounts SET label = ?, imap_host = ?, imap_port = ?, tls_mode = ?,
				smtp_host = ?, smtp_port = ?, smtp_tls_mode = ?, display_name = ?, send_as_addresses = ?,
				username = ?, enabled = ?, password_enc = ?
			WHERE id = ? AND user_id = ?`,
			p.Label, p.Host, p.Port, p.TLSMode, p.SMTPHost, p.SMTPPort, p.SMTPTLSMode,
			p.DisplayName, marshalStrings(p.SendAsAddresses),
			p.Username, p.Enabled, p.PasswordEnc, id, userID)
	} else {
		res, err = s.db.ExecContext(ctx, `
			UPDATE mail_accounts SET label = ?, imap_host = ?, imap_port = ?, tls_mode = ?,
				smtp_host = ?, smtp_port = ?, smtp_tls_mode = ?, display_name = ?, send_as_addresses = ?,
				username = ?, enabled = ?
			WHERE id = ? AND user_id = ?`,
			p.Label, p.Host, p.Port, p.TLSMode, p.SMTPHost, p.SMTPPort, p.SMTPTLSMode,
			p.DisplayName, marshalStrings(p.SendAsAddresses),
			p.Username, p.Enabled, id, userID)
	}
	if err != nil {
		return fmt.Errorf("update mail_account: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *mailAccountStore) Delete(ctx context.Context, userID, id int64) error {
	defer trackDBOp("delete", "mail_accounts", "Delete")()
	res, err := s.db.ExecContext(ctx, `DELETE FROM mail_accounts WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return fmt.Errorf("delete mail_account: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *mailAccountStore) RecordSync(ctx context.Context, id int64, at time.Time, errMsg string, initialDone bool) error {
	defer trackDBOp("update", "mail_accounts", "RecordSync")()
	initial := 0
	if initialDone {
		initial = 1
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE mail_accounts SET last_sync_at = ?, last_error = ?, syncing = 0,
			initial_sync_done = CASE WHEN ? = 1 THEN 1 ELSE initial_sync_done END
		WHERE id = ?`,
		at.Unix(), errMsg, initial, id)
	return err
}

func (s *mailAccountStore) SetSyncing(ctx context.Context, id int64, syncing bool) error {
	defer trackDBOp("update", "mail_accounts", "SetSyncing")()
	v := 0
	if syncing {
		v = 1
	}
	_, err := s.db.ExecContext(ctx, `UPDATE mail_accounts SET syncing = ? WHERE id = ?`, v, id)
	return err
}
