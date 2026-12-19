package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/geekgonecrazy/courier/store"
)

type calendarEventStore struct{ db *sql.DB }

const calendarEventCols = `id, account_id, calendar_id, uid, recurrence_id, path, summary, start_at, end_at, start_tz,
	end_tz, all_day, location, description, recurrence_rule, ical, etag, updated_at`

func scanCalendarEvent(row scanner) (*store.CalendarEvent, error) {
	var (
		e               store.CalendarEvent
		startAt, endAt  sql.NullInt64
		allDay, updated int64
	)
	if err := row.Scan(&e.ID, &e.AccountID, &e.CalendarID, &e.UID, &e.RecurrenceID, &e.Path, &e.Summary, &startAt,
		&endAt, &e.StartTZ, &e.EndTZ, &allDay, &e.Location, &e.Description, &e.RecurrenceRule, &e.ICal, &e.ETag,
		&updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	e.StartAt = time.Unix(startAt.Int64, 0).UTC()
	if endAt.Valid {
		t := time.Unix(endAt.Int64, 0).UTC()
		e.EndAt = &t
	}
	e.AllDay = allDay != 0
	e.UpdatedAt = time.Unix(updated, 0).UTC()
	return &e, nil
}

// ownedCalendar restricts a calendar id to those belonging to the user's accounts.
const ownedCalendar = `calendar_id IN (SELECT c.id FROM calendars c JOIN calendar_accounts a ON a.id = c.account_id
	WHERE a.user_id = ?)`

// ListRecurring returns the events that repeat, so a listing can expand the
// occurrences that fall in its window even when the first start is far away.
func (s *calendarEventStore) ListRecurring(ctx context.Context, userID, calendarID int64) ([]*store.CalendarEvent, error) {
	defer trackDBOp("select", "calendar_events", "ListRecurring")()
	rows, err := s.db.QueryContext(ctx, `SELECT `+calendarEventCols+` FROM calendar_events
		WHERE calendar_id = ? AND `+ownedCalendar+` AND recurrence_id = ''
		  AND (recurrence_rule <> '' OR ical LIKE '%RDATE%')
		ORDER BY id`, calendarID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*store.CalendarEvent
	for rows.Next() {
		e, err := scanCalendarEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *calendarEventStore) List(ctx context.Context, userID, calendarID int64, from, to time.Time, limit int32) ([]*store.CalendarEvent, error) {
	defer trackDBOp("select", "calendar_events", "List")()
	if limit <= 0 {
		limit = 250
	}
	// Overlap: an event touches the window when it starts before the window
	// ends and (has no end or) ends after the window starts.
	rows, err := s.db.QueryContext(ctx, `SELECT `+calendarEventCols+` FROM calendar_events
		WHERE calendar_id = ? AND `+ownedCalendar+` AND start_at < ? AND (end_at IS NULL OR end_at > ?)
		ORDER BY start_at, id LIMIT ?`, calendarID, userID, to.Unix(), from.Unix(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*store.CalendarEvent
	for rows.Next() {
		e, err := scanCalendarEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *calendarEventStore) Get(ctx context.Context, userID, id int64) (*store.CalendarEvent, error) {
	defer trackDBOp("select", "calendar_events", "Get")()
	return scanCalendarEvent(s.db.QueryRowContext(ctx, `SELECT `+calendarEventCols+` FROM calendar_events
		WHERE id = ? AND `+ownedCalendar, id, userID))
}

func (s *calendarEventStore) Upsert(ctx context.Context, e *store.CalendarEvent) error {
	defer trackDBOp("write", "calendar_events", "Upsert")()
	var endAt any
	if e.EndAt != nil {
		endAt = e.EndAt.Unix()
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO calendar_events(account_id, calendar_id, uid, recurrence_id, path, summary, start_at, end_at,
			start_tz, end_tz, all_day, location, description, recurrence_rule, ical, etag, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(calendar_id, uid, recurrence_id) DO UPDATE SET
			account_id = excluded.account_id,
			path = excluded.path,
			summary = excluded.summary,
			start_at = excluded.start_at,
			end_at = excluded.end_at,
			start_tz = excluded.start_tz,
			end_tz = excluded.end_tz,
			all_day = excluded.all_day,
			location = excluded.location,
			description = excluded.description,
			recurrence_rule = excluded.recurrence_rule,
			ical = excluded.ical,
			etag = excluded.etag,
			updated_at = excluded.updated_at`,
		e.AccountID, e.CalendarID, e.UID, e.RecurrenceID, e.Path, e.Summary, e.StartAt.Unix(), endAt, e.StartTZ,
		e.EndTZ, boolInt(e.AllDay), e.Location, e.Description, e.RecurrenceRule, e.ICal, e.ETag, e.UpdatedAt.Unix())
	if err != nil {
		return err
	}
	// For an upsert SQLite reports the row id of the existing row.
	if id, err := res.LastInsertId(); err == nil {
		e.ID = id
	}
	return nil
}

func (s *calendarEventStore) DeleteByPaths(ctx context.Context, calendarID int64, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	defer trackDBOp("delete", "calendar_events", "DeleteByPaths")()
	return withTx(s.db, ctx, func(tx *sql.Tx) error {
		for _, p := range paths {
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM calendar_events WHERE calendar_id = ? AND path = ?`, calendarID, p); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *calendarEventStore) DeleteAllForCalendar(ctx context.Context, calendarID int64) error {
	defer trackDBOp("delete", "calendar_events", "DeleteAllForCalendar")()
	_, err := s.db.ExecContext(ctx, `DELETE FROM calendar_events WHERE calendar_id = ?`, calendarID)
	return err
}
