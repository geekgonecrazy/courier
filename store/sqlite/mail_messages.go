package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/geekgonecrazy/courier/store"
)

type mailMessageStore struct{ db *sql.DB }

// summaryCols are the columns of a message summary: everything except the
// bodies and raw bytes. Order must match scanMessage. The unsubscribe
// metadata columns come from mail_message_unsubscribe (LEFT JOIN alias mu).
const summaryBodyCols = `id, account_id, folder_id, uid_validity, uid, message_id, subject, from_json, to_json, cc_json,
	participants, sent_at, internal_at, size, seen, flagged, draft, answered, attachments_json, preview`

// summaryMetaColsFor builds the unsubscribe metadata columns for a message
// joined to mail_message_unsubscribe as mu. unsubscribed_at is looked up from
// mail_unsubscribes so it reflects an unsubscribe made after the message was
// synced without having to rewrite every matching message row.
func summaryMetaColsFor(alias string) string {
	meta := `COALESCE(mu.list_id, '') AS list_id,
	COALESCE(mu.unsubscribe_json, '{}') AS unsubscribe_json,
	COALESCE(mu.available, 0) AS unsubscribe_available,
	COALESCE(mu.after_unsubscribe, 0) AS after_unsubscribe,
	COALESCE(mu.from_email, '') AS from_email,
	COALESCE((
		SELECT MAX(u.requested_at) FROM mail_unsubscribes u
		WHERE u.user_id = (SELECT a.user_id FROM mail_accounts a WHERE a.id = ` + alias + `.account_id)
		  AND u.status = 'succeeded'
		  AND (
			(u.list_id <> '' AND mu.list_id <> '' AND u.list_id = mu.list_id)
			OR ((u.list_id = '' OR mu.list_id = '') AND u.sender_email <> '' AND u.sender_email = mu.from_email)
		  )
	), 0) AS unsubscribed_at`
	return meta
}

func summaryColsFor(alias string) string {
	return prefixCols(alias, summaryBodyCols) + ", " + summaryMetaColsFor(alias) + ", " +
		prefixCols(alias, "present, created_at, updated_at")
}

// searchWord splits a user query into index terms the same way the
// unicode61 tokenizer splits documents: runs of letters and digits.
var searchWord = regexp.MustCompile(`[\p{L}\p{N}]+`)

// BuildSearchQuery turns free text into an FTS5 expression: each word becomes
// a prefix term, all of which must match. Anything the tokenizer would drop
// (quotes, operators, punctuation) is dropped here too, so user input can
// never inject FTS5 syntax.
func BuildSearchQuery(q string, maxTerms int) string {
	words := searchWord.FindAllString(q, maxTerms)
	parts := make([]string, 0, len(words))
	for _, w := range words {
		parts = append(parts, strings.ToLower(w)+"*")
	}
	return strings.Join(parts, " ")
}

func marshalJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	return string(b)
}

func decodeAddresses(s string) []store.MailAddress {
	if s == "" {
		return nil
	}
	var out []store.MailAddress
	_ = json.Unmarshal([]byte(s), &out)
	return out
}

func decodeAttachments(s string) []store.MailAttachment {
	if s == "" {
		return nil
	}
	var out []store.MailAttachment
	_ = json.Unmarshal([]byte(s), &out)
	return out
}

// scanner is satisfied by *sql.Row and *sql.Rows.
type scanner interface{ Scan(dest ...any) error }

// scanMessage reads the summaryCols into m, then any extra columns into
// extra (used for the body columns).
func scanMessage(row scanner, m *store.MailMessage, extra ...any) error {
	var (
		fromJSON, toJSON, ccJSON, attJSON string
		listID, unsubJSON, fromEmail      string
		sentAt                            sql.NullInt64
		internalAt                        int64
		seen, flagged, draft, answered    int64
		unsubAvailable, afterUnsubscribe  int64
		unsubscribedAt                    sql.NullInt64
		present, created, updated         int64
	)
	dest := []any{&m.ID, &m.AccountID, &m.FolderID, &m.UIDValidity, &m.UID, &m.MessageID, &m.Subject,
		&fromJSON, &toJSON, &ccJSON, &m.Participants, &sentAt, &internalAt, &m.Size,
		&seen, &flagged, &draft, &answered, &attJSON, &m.Preview,
		&listID, &unsubJSON, &unsubAvailable, &afterUnsubscribe, &fromEmail, &unsubscribedAt,
		&present, &created, &updated}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		return err
	}
	if fromJSON != "" && fromJSON != "null" {
		var a store.MailAddress
		if json.Unmarshal([]byte(fromJSON), &a) == nil {
			m.From = &a
		}
	}
	m.To = decodeAddresses(toJSON)
	m.Cc = decodeAddresses(ccJSON)
	m.Attachments = decodeAttachments(attJSON)
	if unsubJSON != "" && unsubJSON != "null" {
		_ = json.Unmarshal([]byte(unsubJSON), &m.Unsubscribe)
	}
	m.Unsubscribe.ListID = listID
	m.AfterUnsubscribe = afterUnsubscribe != 0
	if unsubscribedAt.Valid && unsubscribedAt.Int64 > 0 {
		t := time.Unix(unsubscribedAt.Int64, 0).UTC()
		m.UnsubscribedAt = &t
	}
	_ = unsubAvailable // availability is derived from URIs; the column is for filtering
	if sentAt.Valid {
		t := time.Unix(sentAt.Int64, 0).UTC()
		m.SentAt = &t
	}
	m.InternalAt = time.Unix(internalAt, 0).UTC()
	m.Seen = seen != 0
	m.Flagged = flagged != 0
	m.Draft = draft != 0
	m.Answered = answered != 0
	m.Present = present != 0
	m.CreatedAt = time.Unix(created, 0).UTC()
	m.UpdatedAt = time.Unix(updated, 0).UTC()
	return nil
}

// prefixCols qualifies a column list with a table alias.
func prefixCols(alias, cols string) string {
	parts := strings.Split(cols, ",")
	for i, p := range parts {
		parts[i] = alias + "." + strings.TrimSpace(p)
	}
	return strings.Join(parts, ", ")
}

// ownedFolderFor restricts a folder id to those belonging to the user's accounts.
func ownedFolderFor(alias string) string {
	return alias + `.folder_id IN (SELECT f.id FROM mail_folders f JOIN mail_accounts a ON a.id = f.account_id
	WHERE a.user_id = ?)`
}

func (s *mailMessageStore) List(ctx context.Context, userID int64, f store.MessageListFilter) ([]*store.MailMessage, *int32, error) {
	defer trackDBOp("select", "mail_messages", "List")()
	if f.Limit <= 0 {
		f.Limit = 50
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	q := `SELECT ` + summaryColsFor("m") + ` FROM mail_messages m
		LEFT JOIN mail_message_unsubscribe mu ON mu.message_id = m.id
		WHERE m.folder_id = ? AND m.present = 1 AND ` + ownedFolderFor("m")
	args := []any{f.FolderID, userID}
	if f.UnreadOnly {
		q += ` AND m.seen = 0`
	}
	if f.UnsubscribableOnly {
		q += ` AND mu.available = 1`
	}
	if f.AfterUnsubscribeOnly {
		q += ` AND mu.after_unsubscribe = 1`
	}
	// Newest first by the arrival date the server gave each message
	// (INTERNALDATE), not by UID: some mailboxes have UIDs that do not
	// follow arrival order (iCloud's "Business" does not), and ordering
	// by UID showed their oldest messages first. Fetch one extra row to
	// learn whether another page exists.
	q += ` ORDER BY m.internal_at DESC, m.uid DESC, m.id DESC LIMIT ? OFFSET ?`
	args = append(args, f.Limit+1, f.Offset)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var out []*store.MailMessage
	for rows.Next() {
		m := &store.MailMessage{}
		if err := scanMessage(rows, m); err != nil {
			return nil, nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	var next *int32
	if int32(len(out)) > f.Limit {
		out = out[:f.Limit]
		n := f.Offset + f.Limit
		next = &n
	}
	return out, next, nil
}

// placeholders returns n comma-separated SQL parameter markers ("?, ?, ?").
func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// likeEscaper escapes the LIKE wildcards so user input matches literally
// (the ESCAPE '\' clause is set on the generated conditions).
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// likeContains is the LIKE pattern matching s as a substring, case-insensitively
// for ASCII (SQLite's LIKE folds ASCII letters; addresses and names are
// mostly ASCII and the stored JSON keeps the original case).
func likeContains(s string) string {
	return "%" + likeEscaper.Replace(strings.ToLower(strings.TrimSpace(s))) + "%"
}

func (s *mailMessageStore) Search(ctx context.Context, userID int64, f store.MessageSearchFilter) ([]*store.MailMessage, *int32, error) {
	defer trackDBOp("select", "mail_fts", "Search")()
	match := BuildSearchQuery(f.Query, 8)
	from := strings.TrimSpace(f.From)
	to := strings.TrimSpace(f.To)
	if match == "" && from == "" && to == "" && !f.UnsubscribableOnly && !f.AfterUnsubscribeOnly {
		return nil, nil, nil
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	var q string
	var args []any
	if match != "" {
		q = `SELECT ` + summaryColsFor("m") + ` FROM mail_fts
			JOIN mail_messages m ON m.id = mail_fts.rowid
			LEFT JOIN mail_message_unsubscribe mu ON mu.message_id = m.id
			WHERE mail_fts MATCH ? AND m.present = 1
			  AND m.account_id IN (SELECT id FROM mail_accounts WHERE user_id = ?)`
		args = []any{match, userID}
	} else {
		q = `SELECT ` + summaryColsFor("m") + ` FROM mail_messages m
			LEFT JOIN mail_message_unsubscribe mu ON mu.message_id = m.id
			WHERE m.present = 1
			  AND m.account_id IN (SELECT id FROM mail_accounts WHERE user_id = ?)`
		args = []any{userID}
	}
	if from != "" {
		q += ` AND lower(m.from_json) LIKE ? ESCAPE '\'`
		args = append(args, likeContains(from))
	}
	if to != "" {
		pattern := likeContains(to)
		q += ` AND (lower(m.to_json) LIKE ? ESCAPE '\' OR lower(m.cc_json) LIKE ? ESCAPE '\')`
		args = append(args, pattern, pattern)
	}
	if f.UnsubscribableOnly {
		q += ` AND mu.available = 1`
	}
	if f.AfterUnsubscribeOnly {
		q += ` AND mu.after_unsubscribe = 1`
	}
	if f.AccountID != 0 {
		q += ` AND m.account_id = ?`
		args = append(args, f.AccountID)
	}
	if len(f.FolderIDs) > 0 {
		q += ` AND m.folder_id IN (` + placeholders(len(f.FolderIDs)) + `)`
		for _, id := range f.FolderIDs {
			args = append(args, id)
		}
	}
	if len(f.ExcludeFolderIDs) > 0 {
		q += ` AND m.folder_id NOT IN (` + placeholders(len(f.ExcludeFolderIDs)) + `)`
		for _, id := range f.ExcludeFolderIDs {
			args = append(args, id)
		}
	}
	q += ` ORDER BY m.internal_at DESC, m.uid DESC, m.id DESC LIMIT ? OFFSET ?`
	// Fetch one extra row to learn whether another page exists.
	args = append(args, limit+1, offset)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("search: %w", err)
	}
	defer rows.Close()
	var out []*store.MailMessage
	for rows.Next() {
		m := &store.MailMessage{}
		if err := scanMessage(rows, m); err != nil {
			return nil, nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	var next *int32
	if int32(len(out)) > limit {
		out = out[:limit]
		n := offset + limit
		next = &n
	}
	return out, next, nil
}

func (s *mailMessageStore) Get(ctx context.Context, userID, id int64) (*store.MailMessage, error) {
	defer trackDBOp("select", "mail_messages", "Get")()
	return s.get(ctx, `m.id = ? AND m.account_id IN (SELECT id FROM mail_accounts WHERE user_id = ?)`, id, userID)
}

func (s *mailMessageStore) GetForSync(ctx context.Context, id int64) (*store.MailMessage, error) {
	defer trackDBOp("select", "mail_messages", "GetForSync")()
	return s.get(ctx, `m.id = ?`, id)
}

// get loads a present message with its text and HTML bodies (not the raw
// MIME bytes, which only the sync engine needs).
func (s *mailMessageStore) get(ctx context.Context, where string, args ...any) (*store.MailMessage, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+summaryColsFor("m")+`, m.body_text, m.body_html
		FROM mail_messages m
		LEFT JOIN mail_message_unsubscribe mu ON mu.message_id = m.id
		WHERE `+where+` AND m.present = 1`, args...)
	m := &store.MailMessage{}
	if err := scanMessage(row, m, &m.BodyText, &m.BodyHTML); err != nil {
		return nil, err
	}
	return m, nil
}

func (s *mailMessageStore) Upsert(ctx context.Context, m *store.MailMessage) error {
	defer trackDBOp("write", "mail_messages", "Upsert")()
	var fromJSON any
	if m.From != nil {
		fromJSON = marshalJSON(*m.From)
	}
	var sentAt any
	if m.SentAt != nil {
		sentAt = m.SentAt.Unix()
	}
	raw := m.Raw
	if raw == nil {
		raw = []byte{}
	}
	fromEmail := ""
	if m.From != nil {
		fromEmail = strings.ToLower(strings.TrimSpace(m.From.Email))
	}
	now := time.Now().Unix()
	return withTx(s.db, ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO mail_messages(account_id, folder_id, uid_validity, uid, message_id, subject, from_json, to_json,
				cc_json, participants, sent_at, internal_at, size, seen, flagged, draft, answered, attachments_json,
				preview, body_text, body_html, raw, sha256, present, created_at, updated_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
			ON CONFLICT(folder_id, uid_validity, uid) DO UPDATE SET
				account_id = excluded.account_id,
				message_id = excluded.message_id,
				subject = excluded.subject,
				from_json = excluded.from_json,
				to_json = excluded.to_json,
				cc_json = excluded.cc_json,
				participants = excluded.participants,
				sent_at = excluded.sent_at,
				internal_at = excluded.internal_at,
				size = excluded.size,
				seen = excluded.seen,
				flagged = excluded.flagged,
				draft = excluded.draft,
				answered = excluded.answered,
				attachments_json = excluded.attachments_json,
				preview = excluded.preview,
				body_text = excluded.body_text,
				body_html = excluded.body_html,
				raw = excluded.raw,
				sha256 = excluded.sha256,
				present = 1,
				updated_at = excluded.updated_at`,
			m.AccountID, m.FolderID, m.UIDValidity, m.UID, m.MessageID, m.Subject, fromJSON,
			marshalJSON(m.To), marshalJSON(m.Cc), m.Participants, sentAt, m.InternalAt.Unix(), m.Size,
			boolInt(m.Seen), boolInt(m.Flagged), boolInt(m.Draft), boolInt(m.Answered), marshalJSON(m.Attachments),
			m.Preview, m.BodyText, m.BodyHTML, raw, m.SHA256, now, now)
		if err != nil {
			return fmt.Errorf("upsert message: %w", err)
		}
		var id int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM mail_messages WHERE folder_id = ? AND uid_validity = ? AND uid = ?`,
			m.FolderID, m.UIDValidity, m.UID).Scan(&id); err != nil {
			return fmt.Errorf("read upserted message id: %w", err)
		}
		// Metadata lives in its own table so updating it never rewrites the
		// raw MIME blob on mail_messages.
		if _, err := tx.ExecContext(ctx, `INSERT INTO mail_message_unsubscribe(
				message_id, from_email, list_id, unsubscribe_json, available, after_unsubscribe)
			VALUES(?, ?, ?, ?, ?, ?)
			ON CONFLICT(message_id) DO UPDATE SET
				from_email = excluded.from_email,
				list_id = excluded.list_id,
				unsubscribe_json = excluded.unsubscribe_json,
				available = excluded.available,
				after_unsubscribe = excluded.after_unsubscribe`,
			id, fromEmail, m.Unsubscribe.ListID, marshalJSON(m.Unsubscribe),
			boolInt(m.Unsubscribe.HasUnsubscribe()), boolInt(m.AfterUnsubscribe)); err != nil {
			return fmt.Errorf("upsert message unsubscribe metadata: %w", err)
		}
		return nil
	})
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (s *mailMessageStore) StoredUIDs(ctx context.Context, folderID int64, uidValidity uint32) ([]uint32, error) {
	defer trackDBOp("select", "mail_messages", "StoredUIDs")()
	return s.uids(ctx, `SELECT uid FROM mail_messages WHERE folder_id = ? AND uid_validity = ? ORDER BY uid`,
		folderID, uidValidity)
}

func (s *mailMessageStore) PresentFlags(ctx context.Context, folderID int64, uidValidity uint32) (map[uint32]store.MessageFlags, error) {
	defer trackDBOp("select", "mail_messages", "PresentFlags")()
	rows, err := s.db.QueryContext(ctx, `SELECT uid, seen, flagged, draft, answered FROM mail_messages
		WHERE folder_id = ? AND uid_validity = ? AND present = 1 ORDER BY uid`, folderID, uidValidity)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[uint32]store.MessageFlags)
	for rows.Next() {
		var (
			uid                            uint32
			seen, flagged, draft, answered int64
		)
		if err := rows.Scan(&uid, &seen, &flagged, &draft, &answered); err != nil {
			return nil, err
		}
		out[uid] = store.MessageFlags{Seen: seen != 0, Flagged: flagged != 0, Draft: draft != 0, Answered: answered != 0}
	}
	return out, rows.Err()
}

func (s *mailMessageStore) uids(ctx context.Context, q string, args ...any) ([]uint32, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []uint32
	for rows.Next() {
		var u uint32
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *mailMessageStore) Relocate(ctx context.Context, id, folderID int64, uidValidity, uid uint32) error {
	defer trackDBOp("write", "mail_messages", "Relocate")()
	return withTx(s.db, ctx, func(tx *sql.Tx) error {
		// Any other row for this UID in the destination is a copy a sync
		// stored meanwhile, or a stale row from an earlier UIDVALIDITY; it is
		// replaced by the original row, which keeps its ID.
		if _, err := tx.ExecContext(ctx, `DELETE FROM mail_messages
			WHERE folder_id = ? AND uid = ? AND id <> ?`, folderID, uid, id); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE mail_messages
			SET folder_id = ?, uid_validity = ?, uid = ?, present = 1, updated_at = ?
			WHERE id = ?`, folderID, uidValidity, uid, time.Now().Unix(), id)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err == nil && n != 1 {
			return store.ErrNotFound
		}
		return nil
	})
}

func (s *mailMessageStore) MarkAbsent(ctx context.Context, folderID int64, uidValidity uint32, uids []uint32) error {
	if len(uids) == 0 {
		return nil
	}
	defer trackDBOp("update", "mail_messages", "MarkAbsent")()
	return withTx(s.db, ctx, func(tx *sql.Tx) error {
		now := time.Now().Unix()
		for _, uid := range uids {
			if _, err := tx.ExecContext(ctx, `UPDATE mail_messages SET present = 0, updated_at = ?
				WHERE folder_id = ? AND uid_validity = ? AND uid = ? AND present = 1`, now, folderID, uidValidity, uid); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *mailMessageStore) MarkAllAbsent(ctx context.Context, folderID int64, uidValidity uint32) error {
	defer trackDBOp("update", "mail_messages", "MarkAllAbsent")()
	_, err := s.db.ExecContext(ctx, `UPDATE mail_messages SET present = 0, updated_at = ?
		WHERE folder_id = ? AND uid_validity = ? AND present = 1`, time.Now().Unix(), folderID, uidValidity)
	return err
}

func (s *mailMessageStore) SetFlags(ctx context.Context, folderID int64, uidValidity uint32, flags map[uint32]store.MessageFlags) error {
	if len(flags) == 0 {
		return nil
	}
	defer trackDBOp("update", "mail_messages", "SetFlags")()
	return withTx(s.db, ctx, func(tx *sql.Tx) error {
		now := time.Now().Unix()
		for uid, fl := range flags {
			if _, err := tx.ExecContext(ctx, `UPDATE mail_messages
				SET seen = ?, flagged = ?, draft = ?, answered = ?, updated_at = ?
				WHERE folder_id = ? AND uid_validity = ? AND uid = ? AND present = 1`,
				boolInt(fl.Seen), boolInt(fl.Flagged), boolInt(fl.Draft), boolInt(fl.Answered), now,
				folderID, uidValidity, uid); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *mailMessageStore) ListUnsubscribeBacklog(ctx context.Context, accountID int64, limit int) ([]store.UnsubscribeBacklogItem, error) {
	defer trackDBOp("select", "mail_messages", "ListUnsubscribeBacklog")()
	if limit <= 0 {
		limit = 500
	}
	// Only the leading bytes are needed (headers typically fit well within
	// this); substr avoids loading whole multi-megabyte attachments for
	// messages that predate header scanning.
	rows, err := s.db.QueryContext(ctx, `SELECT m.id,
			lower(trim(CASE
				WHEN json_valid(m.from_json) THEN coalesce(json_extract(m.from_json, '$.email'), '')
				ELSE ''
			END)),
			m.internal_at, substr(m.raw, 1, 131072)
		FROM mail_messages m
		LEFT JOIN mail_message_unsubscribe mu ON mu.message_id = m.id
		WHERE m.account_id = ? AND m.present = 1 AND mu.message_id IS NULL
		ORDER BY m.id LIMIT ?`, accountID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.UnsubscribeBacklogItem
	for rows.Next() {
		var (
			item       store.UnsubscribeBacklogItem
			internalAt int64
		)
		if err := rows.Scan(&item.ID, &item.FromEmail, &internalAt, &item.Raw); err != nil {
			return nil, err
		}
		item.InternalAt = time.Unix(internalAt, 0).UTC()
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *mailMessageStore) SetUnsubscribeMetadata(ctx context.Context, updates []store.UnsubscribeMetadataUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	defer trackDBOp("update", "mail_message_unsubscribe", "SetUnsubscribeMetadata")()
	return withTx(s.db, ctx, func(tx *sql.Tx) error {
		for _, u := range updates {
			if _, err := tx.ExecContext(ctx, `INSERT INTO mail_message_unsubscribe(
					message_id, from_email, list_id, unsubscribe_json, available, after_unsubscribe)
				VALUES(?, ?, ?, ?, ?, ?)
				ON CONFLICT(message_id) DO UPDATE SET
					from_email = excluded.from_email,
					list_id = excluded.list_id,
					unsubscribe_json = excluded.unsubscribe_json,
					available = excluded.available,
					after_unsubscribe = excluded.after_unsubscribe`,
				u.ID, u.FromEmail, u.Info.ListID, marshalJSON(u.Info),
				boolInt(u.Info.HasUnsubscribe()), boolInt(u.AfterUnsubscribe)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *mailMessageStore) SetSeen(ctx context.Context, userID, id int64, seen bool) (*store.MailMessage, error) {
	defer trackDBOp("update", "mail_messages", "SetSeen")()
	res, err := s.db.ExecContext(ctx, `UPDATE mail_messages SET seen = ?, updated_at = ?
		WHERE id = ? AND present = 1 AND account_id IN (SELECT id FROM mail_accounts WHERE user_id = ?)`,
		boolInt(seen), time.Now().Unix(), id, userID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, store.ErrNotFound
	}
	return s.Get(ctx, userID, id)
}
