-- 0001_init.sql -- baseline schema: users, sessions, OAuth authorization server

PRAGMA foreign_keys = ON;

CREATE TABLE IF NOT EXISTS users (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    email           TEXT NOT NULL UNIQUE COLLATE NOCASE,
    password_hash   TEXT NOT NULL,
    name            TEXT NOT NULL DEFAULT '',
    created_at      INTEGER NOT NULL  -- unix seconds
);

CREATE TABLE IF NOT EXISTS refresh_tokens (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id         INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash      TEXT NOT NULL UNIQUE,         -- sha256 of opaque token
    family_id       TEXT NOT NULL,                -- shared across rotation chain; reuse → revoke whole family
    expires_at      INTEGER NOT NULL,
    created_at      INTEGER NOT NULL,
    revoked_at      INTEGER,                      -- null = active
    user_agent      TEXT NOT NULL DEFAULT '',
    -- OAuth-issued tokens link to their DCR client (empty client_id = browser
    -- session). scope records what was granted.
    client_id       TEXT NOT NULL DEFAULT '',
    scope           TEXT NOT NULL DEFAULT '',
    last_used_at    INTEGER                       -- rotation time, for the "last active" UI
);
CREATE INDEX IF NOT EXISTS idx_refresh_tokens_user ON refresh_tokens(user_id);
CREATE INDEX IF NOT EXISTS idx_refresh_tokens_family ON refresh_tokens(family_id);
CREATE INDEX IF NOT EXISTS idx_refresh_tokens_client ON refresh_tokens(client_id);

-- Dynamically registered MCP clients (RFC 7591). One row per connected app;
-- revoking an app is handled by RevokeByClient on refresh_tokens.
CREATE TABLE IF NOT EXISTS oauth_clients (
    client_id     TEXT PRIMARY KEY,
    name          TEXT NOT NULL DEFAULT '',
    redirect_uris TEXT NOT NULL DEFAULT '[]',  -- JSON array of exact-match URIs
    created_at    INTEGER NOT NULL
);

-- One-time authorization codes (RFC 6749 §4.1.2). Hashed like refresh tokens.
-- Short TTL; consumed_at marks single use.
CREATE TABLE IF NOT EXISTS oauth_codes (
    code_hash        TEXT PRIMARY KEY,
    user_id          INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    client_id        TEXT NOT NULL REFERENCES oauth_clients(client_id) ON DELETE CASCADE,
    redirect_uri     TEXT NOT NULL,
    scope            TEXT NOT NULL DEFAULT '',
    code_challenge   TEXT NOT NULL,
    challenge_method TEXT NOT NULL DEFAULT 'S256',
    expires_at       INTEGER NOT NULL,
    consumed_at      INTEGER,
    created_at       INTEGER NOT NULL
);
