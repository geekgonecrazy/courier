package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/geekgonecrazy/courier/store"
)

type calendarStore struct{ db *sql.DB }

const calendarCols = `id, account_id, path, name, description, color, sync_token, last_sync_at, created_at`

func scanCalendar(row scanner) (*store.Calendar, error) {
	var (
		c        store.Calendar
		lastSync sql.NullInt64
		created  int64
	)
	if err := row.Scan(&c.ID, &c.AccountID, &c.Path, &c.Name, &c.Desc, &c.Color, &c.SyncToken, &lastSync, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	if lastSync.Valid {
		t := time.Unix(lastSync.Int64, 0).UTC()
		c.LastSyncAt = &t
	}
	c.CreatedAt = time.Unix(created, 0).UTC()
	return &c, nil
}

func (s *calendarStore) query(ctx context.Context, q string, args ...any) ([]*store.Calendar, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+calendarCols+` FROM calendars `+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*store.Calendar
	for rows.Next() {
		c, err := scanCalendar(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *calendarStore) List(ctx context.Context, userID, accountID int64) ([]*store.Calendar, error) {
	defer trackDBOp("select", "calendars", "List")()
	return s.query(ctx, `WHERE account_id = ? AND account_id IN
		(SELECT id FROM calendar_accounts WHERE user_id = ?) ORDER BY name, id`, accountID, userID)
}

func (s *calendarStore) Get(ctx context.Context, userID, id int64) (*store.Calendar, error) {
	defer trackDBOp("select", "calendars", "Get")()
	return scanCalendar(s.db.QueryRowContext(ctx, `SELECT `+calendarCols+` FROM calendars
		WHERE id = ? AND account_id IN (SELECT id FROM calendar_accounts WHERE user_id = ?)`, id, userID))
}

func (s *calendarStore) GetForSync(ctx context.Context, id int64) (*store.Calendar, error) {
	defer trackDBOp("select", "calendars", "GetForSync")()
	return scanCalendar(s.db.QueryRowContext(ctx,
		`SELECT `+calendarCols+` FROM calendars WHERE id = ?`, id))
}

// SyncList makes the account's calendars match the server's list. Calendars
// that still exist keep their row and sync token; new ones are inserted;
// vanished ones are deleted (their events go with them and a full sync
// restores everything if the calendar ever comes back).
func (s *calendarStore) SyncList(ctx context.Context, accountID int64, specs []store.CalendarSpec) ([]*store.Calendar, error) {
	defer trackDBOp("write", "calendars", "SyncList")()
	now := time.Now().Unix()
	err := withTx(s.db, ctx, func(tx *sql.Tx) error {
		keep := make(map[string]bool, len(specs))
		for _, sp := range specs {
			keep[sp.Path] = true
			_, err := tx.ExecContext(ctx, `
				INSERT INTO calendars(account_id, path, name, description, color, created_at)
				VALUES(?, ?, ?, ?, ?, ?)
				ON CONFLICT(account_id, path) DO UPDATE SET
					name = excluded.name, description = excluded.description, color = excluded.color`,
				accountID, sp.Path, sp.Name, sp.Desc, sp.Color, now)
			if err != nil {
				return fmt.Errorf("upsert calendar %q: %w", sp.Path, err)
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, path FROM calendars WHERE account_id = ?`, accountID)
		if err != nil {
			return err
		}
		var doomed []int64
		for rows.Next() {
			var id int64
			var path string
			if err := rows.Scan(&id, &path); err != nil {
				rows.Close()
				return err
			}
			if !keep[path] {
				doomed = append(doomed, id)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range doomed {
			if _, err := tx.ExecContext(ctx, `DELETE FROM calendars WHERE id = ?`, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.query(ctx, `WHERE account_id = ? ORDER BY id`, accountID)
}

func (s *calendarStore) SetSyncToken(ctx context.Context, id int64, token string, at time.Time) error {
	defer trackDBOp("update", "calendars", "SetSyncToken")()
	_, err := s.db.ExecContext(ctx,
		`UPDATE calendars SET sync_token = ?, last_sync_at = ? WHERE id = ?`, token, at.Unix(), id)
	return err
}

func (s *calendarStore) Touch(ctx context.Context, id int64, at time.Time) error {
	defer trackDBOp("update", "calendars", "Touch")()
	_, err := s.db.ExecContext(ctx, `UPDATE calendars SET last_sync_at = ? WHERE id = ?`, at.Unix(), id)
	return err
}
