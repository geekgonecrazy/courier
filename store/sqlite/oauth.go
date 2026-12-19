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

// --- OAuth clients (RFC 7591 dynamic registration records) ---

type oauthClientStore struct{ db *sql.DB }

func (s *oauthClientStore) Create(ctx context.Context, c *store.OAuthClient) error {
	defer trackDBOp("insert", "oauth_clients", "Create")()
	uris, err := json.Marshal(c.RedirectURIs)
	if err != nil {
		return fmt.Errorf("marshal redirect_uris: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO oauth_clients(client_id, name, redirect_uris, created_at)
		VALUES(?, ?, ?, ?)`,
		c.ClientID, c.Name, string(uris), c.CreatedAt.Unix())
	if err != nil {
		return fmt.Errorf("insert oauth_client: %w", err)
	}
	return nil
}

func (s *oauthClientStore) Get(ctx context.Context, clientID string) (*store.OAuthClient, error) {
	defer trackDBOp("select", "oauth_clients", "Get")()
	row := s.db.QueryRowContext(ctx, `
		SELECT client_id, name, redirect_uris, created_at FROM oauth_clients WHERE client_id = ?`, clientID)
	return scanOAuthClient(row)
}

func (s *oauthClientStore) List(ctx context.Context) ([]*store.OAuthClient, error) {
	defer trackDBOp("select", "oauth_clients", "List")()
	rows, err := s.db.QueryContext(ctx, `
		SELECT client_id, name, redirect_uris, created_at FROM oauth_clients ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*store.OAuthClient
	for rows.Next() {
		c, err := scanOAuthClient(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *oauthClientStore) Delete(ctx context.Context, clientID string) error {
	defer trackDBOp("delete", "oauth_clients", "Delete")()
	res, err := s.db.ExecContext(ctx, `DELETE FROM oauth_clients WHERE client_id = ?`, clientID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func scanOAuthClient(row interface{ Scan(...any) error }) (*store.OAuthClient, error) {
	var (
		c        store.OAuthClient
		urisJSON string
		made     int64
	)
	if err := row.Scan(&c.ClientID, &c.Name, &urisJSON, &made); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	if err := json.Unmarshal([]byte(urisJSON), &c.RedirectURIs); err != nil {
		return nil, fmt.Errorf("unmarshal redirect_uris: %w", err)
	}
	c.CreatedAt = time.Unix(made, 0).UTC()
	return &c, nil
}

// --- OAuth authorization codes ---

type oauthCodeStore struct{ db *sql.DB }

func (s *oauthCodeStore) Create(ctx context.Context, c *store.OAuthCode) error {
	defer trackDBOp("insert", "oauth_codes", "Create")()
	// Lazy janitor: expired codes have no value, drop them on insert.
	_, _ = s.db.ExecContext(ctx, `DELETE FROM oauth_codes WHERE expires_at < ?`, c.CreatedAt.Unix())

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO oauth_codes(code_hash, user_id, client_id, redirect_uri, scope, code_challenge, challenge_method, expires_at, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.CodeHash, c.UserID, c.ClientID, c.RedirectURI, c.Scope, c.CodeChallenge, c.ChallengeMethod, c.ExpiresAt.Unix(), c.CreatedAt.Unix())
	if err != nil {
		return fmt.Errorf("insert oauth_code: %w", err)
	}
	return nil
}

// Consume atomically marks the code used. The conditional UPDATE makes
// concurrent redemptions safe: exactly one caller flips consumed_at.
func (s *oauthCodeStore) Consume(ctx context.Context, codeHash string, at time.Time) (*store.OAuthCode, error) {
	defer trackDBOp("update", "oauth_codes", "Consume")()

	res, err := s.db.ExecContext(ctx, `
		UPDATE oauth_codes SET consumed_at = ?
		WHERE code_hash = ? AND consumed_at IS NULL AND expires_at >= ?`,
		at.Unix(), codeHash, at.Unix())
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, store.ErrNotFound
	}

	row := s.db.QueryRowContext(ctx, `
		SELECT code_hash, user_id, client_id, redirect_uri, scope, code_challenge, challenge_method, expires_at, consumed_at, created_at
		FROM oauth_codes WHERE code_hash = ?`, codeHash)
	var (
		c        store.OAuthCode
		expires  int64
		made     int64
		consumed sql.NullInt64
	)
	if err := row.Scan(&c.CodeHash, &c.UserID, &c.ClientID, &c.RedirectURI, &c.Scope, &c.CodeChallenge, &c.ChallengeMethod, &expires, &consumed, &made); err != nil {
		return nil, err
	}
	c.ExpiresAt = time.Unix(expires, 0).UTC()
	c.CreatedAt = time.Unix(made, 0).UTC()
	if consumed.Valid {
		ts := time.Unix(consumed.Int64, 0).UTC()
		c.ConsumedAt = &ts
	}
	return &c, nil
}
