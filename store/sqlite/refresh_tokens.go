package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/geekgonecrazy/courier/store"
)

type refreshTokenStore struct{ db *sql.DB }

func (s *refreshTokenStore) Create(ctx context.Context, t *store.RefreshToken) (int64, error) {
	defer trackDBOp("insert", "refresh_tokens", "Create")()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO refresh_tokens(user_id, token_hash, family_id, expires_at, created_at, user_agent, client_id, scope)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
		t.UserID, t.TokenHash, t.FamilyID, t.ExpiresAt.Unix(), t.CreatedAt.Unix(), t.UserAgent, t.ClientID, t.Scope)
	if err != nil {
		return 0, fmt.Errorf("insert refresh_token: %w", err)
	}
	return res.LastInsertId()
}

func (s *refreshTokenStore) GetByHash(ctx context.Context, tokenHash string) (*store.RefreshToken, error) {
	defer trackDBOp("select", "refresh_tokens", "GetByHash")()
	row := s.db.QueryRowContext(ctx, `
		SELECT id, user_id, token_hash, family_id, expires_at, created_at, revoked_at, user_agent, client_id, scope, last_used_at
		FROM refresh_tokens WHERE token_hash = ?`, tokenHash)
	var (
		t             store.RefreshToken
		expires, made int64
		revoked       sql.NullInt64
		lastUsed      sql.NullInt64
	)
	if err := row.Scan(&t.ID, &t.UserID, &t.TokenHash, &t.FamilyID, &expires, &made, &revoked, &t.UserAgent, &t.ClientID, &t.Scope, &lastUsed); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	t.ExpiresAt = time.Unix(expires, 0).UTC()
	t.CreatedAt = time.Unix(made, 0).UTC()
	if revoked.Valid {
		ts := time.Unix(revoked.Int64, 0).UTC()
		t.RevokedAt = &ts
	}
	if lastUsed.Valid {
		ts := time.Unix(lastUsed.Int64, 0).UTC()
		t.LastUsedAt = &ts
	}
	return &t, nil
}

func (s *refreshTokenStore) Revoke(ctx context.Context, id int64, at time.Time) error {
	defer trackDBOp("update", "refresh_tokens", "Revoke")()
	_, err := s.db.ExecContext(ctx,
		`UPDATE refresh_tokens SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`,
		at.Unix(), id)
	return err
}

func (s *refreshTokenStore) RevokeFamily(ctx context.Context, familyID string, at time.Time) error {
	defer trackDBOp("update", "refresh_tokens", "RevokeFamily")()
	_, err := s.db.ExecContext(ctx,
		`UPDATE refresh_tokens SET revoked_at = ? WHERE family_id = ? AND revoked_at IS NULL`,
		at.Unix(), familyID)
	return err
}

func (s *refreshTokenStore) RevokeByClient(ctx context.Context, clientID string, at time.Time) error {
	defer trackDBOp("update", "refresh_tokens", "RevokeByClient")()
	_, err := s.db.ExecContext(ctx,
		`UPDATE refresh_tokens SET revoked_at = ? WHERE client_id = ? AND revoked_at IS NULL`,
		at.Unix(), clientID)
	return err
}

func (s *refreshTokenStore) RevokeAllForUser(ctx context.Context, userID int64, at time.Time) error {
	defer trackDBOp("update", "refresh_tokens", "RevokeAllForUser")()
	_, err := s.db.ExecContext(ctx,
		`UPDATE refresh_tokens SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`,
		at.Unix(), userID)
	return err
}

func (s *refreshTokenStore) TouchLastUsed(ctx context.Context, id int64, at time.Time) error {
	defer trackDBOp("update", "refresh_tokens", "TouchLastUsed")()
	_, err := s.db.ExecContext(ctx,
		`UPDATE refresh_tokens SET last_used_at = ? WHERE id = ?`,
		at.Unix(), id)
	return err
}

func (s *refreshTokenStore) DeleteExpired(ctx context.Context, before time.Time) (int64, error) {
	defer trackDBOp("delete", "refresh_tokens", "DeleteExpired")()
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM refresh_tokens WHERE expires_at < ?`, before.Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *refreshTokenStore) ClientSummaries(ctx context.Context, userID int64) ([]*store.ConnectedAppSummary, error) {
	defer trackDBOp("select", "refresh_tokens", "ClientSummaries")()
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.client_id,
		       COALESCE(MAX(c.name), '(removed app)')  AS name,
		       MIN(r.created_at)                       AS connected_at,
		       MAX(COALESCE(r.last_used_at, r.created_at)) AS last_active,
		       SUM(CASE WHEN r.revoked_at IS NULL THEN 1 ELSE 0 END) > 0 AS active
		FROM refresh_tokens r
		LEFT JOIN oauth_clients c ON c.client_id = r.client_id
		WHERE r.user_id = ? AND r.client_id != ''
		GROUP BY r.client_id
		ORDER BY last_active DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*store.ConnectedAppSummary
	for rows.Next() {
		var (
			sum                   store.ConnectedAppSummary
			connected, lastActive int64
		)
		if err := rows.Scan(&sum.ClientID, &sum.Name, &connected, &lastActive, &sum.Active); err != nil {
			return nil, err
		}
		sum.ConnectedAt = time.Unix(connected, 0).UTC()
		sum.LastActiveAt = time.Unix(lastActive, 0).UTC()
		out = append(out, &sum)
	}
	return out, rows.Err()
}

func (s *refreshTokenStore) HasClient(ctx context.Context, userID int64, clientID string) (bool, error) {
	defer trackDBOp("select", "refresh_tokens", "HasClient")()
	var one int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM refresh_tokens WHERE user_id = ? AND client_id = ? LIMIT 1`,
		userID, clientID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
