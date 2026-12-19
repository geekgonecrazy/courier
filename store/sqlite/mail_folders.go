package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/geekgonecrazy/courier/store"
)

type mailFolderStore struct{ db *sql.DB }

// mailFolderCols are the stored columns of a folder row. Order must match
// scanMailFolder.
const mailFolderCols = `id, account_id, name, delimiter, kind, present, uid_validity, highest_uid, highest_modseq,
	backfill_done, last_sync_at, created_at`

func scanMailFolder(row scanner) (*store.MailFolder, error) {
	var (
		f             store.MailFolder
		present       sql.NullInt64
		backfillDone  sql.NullInt64
		uidValidity   sql.NullInt64
		highestUID    sql.NullInt64
		highestModSeq sql.NullInt64
		lastSync      sql.NullInt64
		created       int64
	)
	if err := row.Scan(&f.ID, &f.AccountID, &f.Name, &f.Delimiter, &f.Kind, &present, &uidValidity, &highestUID,
		&highestModSeq, &backfillDone, &lastSync, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return fillMailFolder(&f, present, backfillDone, uidValidity, highestUID, highestModSeq, lastSync, created)
}

// folderCountsSQL joins each folder with its message counts.
const folderCountsSQL = `
	SELECT f.id, f.account_id, f.name, f.delimiter, f.kind, f.present, f.uid_validity, f.highest_uid,
	       f.highest_modseq, f.backfill_done, f.last_sync_at, f.created_at,
	       COALESCE(c.total, 0), COALESCE(c.unread, 0)
	FROM mail_folders f
	LEFT JOIN (
		SELECT folder_id, COUNT(*) AS total, SUM(CASE WHEN seen = 0 THEN 1 ELSE 0 END) AS unread
		FROM mail_messages WHERE present = 1 GROUP BY folder_id
	) c ON c.folder_id = f.id`

func scanMailFolderWithCounts(row scanner) (*store.MailFolder, error) {
	var (
		f             store.MailFolder
		present       sql.NullInt64
		backfillDone  sql.NullInt64
		uidValidity   sql.NullInt64
		highestUID    sql.NullInt64
		highestModSeq sql.NullInt64
		total, unread sql.NullInt64
		lastSync      sql.NullInt64
		created       int64
	)
	if err := row.Scan(&f.ID, &f.AccountID, &f.Name, &f.Delimiter, &f.Kind, &present, &uidValidity, &highestUID,
		&highestModSeq, &backfillDone, &lastSync, &created, &total, &unread); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	f.TotalCount = int32(total.Int64)
	f.UnreadCount = int32(unread.Int64)
	return fillMailFolder(&f, present, backfillDone, uidValidity, highestUID, highestModSeq, lastSync, created)
}

func fillMailFolder(f *store.MailFolder, present, backfillDone, uidValidity, highestUID, highestModSeq,
	lastSync sql.NullInt64, created int64) (*store.MailFolder, error) {
	f.Present = present.Int64 != 0
	f.BackfillDone = backfillDone.Int64 != 0
	f.UIDValidity = uint32(uidValidity.Int64)
	f.HighestUID = uint32(highestUID.Int64)
	f.HighestModSeq = uint64(highestModSeq.Int64)
	if lastSync.Valid {
		t := time.Unix(lastSync.Int64, 0).UTC()
		f.LastSyncAt = &t
	}
	f.CreatedAt = time.Unix(created, 0).UTC()
	return f, nil
}

func (s *mailFolderStore) List(ctx context.Context, userID, accountID int64) ([]*store.MailFolder, error) {
	defer trackDBOp("select", "mail_folders", "List")()
	rows, err := s.db.QueryContext(ctx, folderCountsSQL+`
		WHERE f.account_id = ? AND f.present = 1 AND f.account_id IN
			(SELECT id FROM mail_accounts WHERE id = ? AND user_id = ?)
		ORDER BY f.name`, accountID, accountID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*store.MailFolder
	for rows.Next() {
		f, err := scanMailFolderWithCounts(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *mailFolderStore) ListForSync(ctx context.Context, accountID int64) ([]*store.MailFolder, error) {
	defer trackDBOp("select", "mail_folders", "ListForSync")()
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+mailFolderCols+` FROM mail_folders WHERE account_id = ? AND present = 1 ORDER BY id`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*store.MailFolder
	for rows.Next() {
		f, err := scanMailFolder(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *mailFolderStore) Get(ctx context.Context, userID, id int64) (*store.MailFolder, error) {
	defer trackDBOp("select", "mail_folders", "Get")()
	row := s.db.QueryRowContext(ctx, `SELECT `+mailFolderCols+` FROM mail_folders
		WHERE id = ? AND account_id IN (SELECT id FROM mail_accounts WHERE user_id = ?)`, id, userID)
	return scanMailFolder(row)
}

func (s *mailFolderStore) GetForSync(ctx context.Context, id int64) (*store.MailFolder, error) {
	defer trackDBOp("select", "mail_folders", "GetForSync")()
	row := s.db.QueryRowContext(ctx, `SELECT `+mailFolderCols+` FROM mail_folders WHERE id = ?`, id)
	return scanMailFolder(row)
}

// SyncList reconciles the account's folder rows with the server's LIST
// result. Folders the server no longer reports keep their row (and cached
// messages) but are marked absent.
func (s *mailFolderStore) SyncList(ctx context.Context, accountID int64, specs []store.FolderSpec) ([]*store.MailFolder, error) {
	defer trackDBOp("write", "mail_folders", "SyncList")()
	now := time.Now().Unix()
	err := withTx(s.db, ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE mail_folders SET present = 0 WHERE account_id = ?`, accountID); err != nil {
			return err
		}
		for _, sp := range specs {
			_, err := tx.ExecContext(ctx, `
				INSERT INTO mail_folders(account_id, name, delimiter, kind, present, created_at)
				VALUES(?, ?, ?, ?, 1, ?)
				ON CONFLICT(account_id, name) DO UPDATE SET
					delimiter = excluded.delimiter, kind = excluded.kind, present = 1`,
				accountID, sp.Name, sp.Delimiter, sp.Kind, now)
			if err != nil {
				return fmt.Errorf("upsert folder %q: %w", sp.Name, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.ListForSync(ctx, accountID)
}

// UpdateSyncState saves UIDVALIDITY and sync bookkeeping.
func (s *mailFolderStore) UpdateSyncState(ctx context.Context, f *store.MailFolder) error {
	defer trackDBOp("update", "mail_folders", "UpdateSyncState")()
	var lastSync any
	if f.LastSyncAt != nil {
		lastSync = f.LastSyncAt.Unix()
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE mail_folders SET uid_validity = ?, highest_uid = ?, highest_modseq = ?, backfill_done = ?,
			last_sync_at = ?
		WHERE id = ?`,
		f.UIDValidity, f.HighestUID, f.HighestModSeq, boolInt(f.BackfillDone), lastSync, f.ID)
	return err
}
