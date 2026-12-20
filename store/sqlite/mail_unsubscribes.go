package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/geekgonecrazy/courier/store"
)

type mailUnsubscribeStore struct{ db *sql.DB }

const mailUnsubscribeCols = `id, user_id, source_account_id, source_message_id, list_id,
	sender_email, sender_name, subject, method, target, status, error, requested_at, completed_at`

func scanMailUnsubscribe(row scanner) (*store.MailUnsubscribeRecord, error) {
	var (
		r                        store.MailUnsubscribeRecord
		sourceAccount, sourceMsg sql.NullInt64
		completed                sql.NullInt64
		requested                int64
	)
	if err := row.Scan(&r.ID, &r.UserID, &sourceAccount, &sourceMsg, &r.ListID,
		&r.SenderEmail, &r.SenderName, &r.Subject, &r.Method, &r.Target, &r.Status, &r.Error,
		&requested, &completed); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	r.SourceAccountID = sourceAccount.Int64
	r.SourceMessageID = sourceMsg.Int64
	r.RequestedAt = time.Unix(requested, 0).UTC()
	if completed.Valid {
		t := time.Unix(completed.Int64, 0).UTC()
		r.CompletedAt = &t
	}
	return &r, nil
}

func nullableID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

func normalizeListKey(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func (s *mailUnsubscribeStore) List(ctx context.Context, userID int64) ([]*store.MailUnsubscribeRecord, error) {
	defer trackDBOp("select", "mail_unsubscribes", "List")()
	rows, err := s.db.QueryContext(ctx, `SELECT `+mailUnsubscribeCols+` FROM mail_unsubscribes
		WHERE user_id = ? ORDER BY requested_at DESC, id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*store.MailUnsubscribeRecord
	for rows.Next() {
		r, err := scanMailUnsubscribe(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *mailUnsubscribeStore) Create(ctx context.Context, r *store.MailUnsubscribeRecord) (int64, error) {
	defer trackDBOp("write", "mail_unsubscribes", "Create")()
	r.ListID = normalizeListKey(r.ListID)
	r.SenderEmail = normalizeListKey(r.SenderEmail)
	res, err := s.db.ExecContext(ctx, `INSERT INTO mail_unsubscribes(
			user_id, source_account_id, source_message_id, list_id, sender_email, sender_name, subject,
			method, target, status, error, requested_at, completed_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.UserID, nullableID(r.SourceAccountID), nullableID(r.SourceMessageID), r.ListID, r.SenderEmail,
		r.SenderName, r.Subject, r.Method, r.Target, r.Status, r.Error, r.RequestedAt.Unix(), nil)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	r.ID = id
	return id, nil
}

func (s *mailUnsubscribeStore) Complete(ctx context.Context, userID, id int64, status, errMsg string, at time.Time) (*store.MailUnsubscribeRecord, error) {
	defer trackDBOp("update", "mail_unsubscribes", "Complete")()
	res, err := s.db.ExecContext(ctx, `UPDATE mail_unsubscribes
		SET status = ?, error = ?, completed_at = ? WHERE id = ? AND user_id = ?`,
		status, errMsg, at.Unix(), id, userID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, store.ErrNotFound
	}
	return scanMailUnsubscribe(s.db.QueryRowContext(ctx,
		`SELECT `+mailUnsubscribeCols+` FROM mail_unsubscribes WHERE id = ? AND user_id = ?`, id, userID))
}

// unsubscribeMatchSQL matches an unsubscribe record u with a list-id and sender
// email. A List-ID match takes precedence when both sides carry one; otherwise
// the sender address is compared. Placeholders: listID, listID, listID, sender.
const unsubscribeMatchSQL = `(
	(u.list_id <> '' AND ? <> '' AND u.list_id = ?)
	OR ((u.list_id = '' OR ? = '') AND u.sender_email <> '' AND u.sender_email = ?)
)`

func (s *mailUnsubscribeStore) MatchesAfterUnsubscribe(ctx context.Context, userID int64, listID, senderEmail string, arrival time.Time) (bool, error) {
	defer trackDBOp("select", "mail_unsubscribes", "MatchesAfterUnsubscribe")()
	listID = normalizeListKey(listID)
	senderEmail = normalizeListKey(senderEmail)
	if listID == "" && senderEmail == "" {
		return false, nil
	}
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM mail_unsubscribes u
		WHERE u.user_id = ? AND u.status = 'succeeded' AND u.requested_at < ?
		  AND `+unsubscribeMatchSQL+` LIMIT 1`,
		userID, arrival.Unix(), listID, listID, listID, senderEmail).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *mailUnsubscribeStore) MarkMessagesAfterUnsubscribe(ctx context.Context, userID int64, listID, senderEmail string, since time.Time, excludeMessageID int64) (int64, error) {
	defer trackDBOp("update", "mail_message_unsubscribe", "MarkMessagesAfterUnsubscribe")()
	listID = normalizeListKey(listID)
	senderEmail = normalizeListKey(senderEmail)
	if listID == "" && senderEmail == "" {
		return 0, nil
	}
	res, err := s.db.ExecContext(ctx, `UPDATE mail_message_unsubscribe
		SET after_unsubscribe = 1
		WHERE after_unsubscribe = 0
		  AND (
			(list_id <> '' AND ? <> '' AND list_id = ?)
			OR ((list_id = '' OR ? = '') AND from_email <> '' AND from_email = ?)
		  )
		  AND EXISTS (
			SELECT 1 FROM mail_messages m
			WHERE m.id = mail_message_unsubscribe.message_id
			  AND m.present = 1 AND m.internal_at > ? AND m.id <> ?
			  AND m.account_id IN (SELECT id FROM mail_accounts WHERE user_id = ?)
		  )`,
		listID, listID, listID, senderEmail, since.Unix(), excludeMessageID, userID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}
