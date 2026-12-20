-- 0004_google.sql -- "Sign in with Google": account columns + pending sign-ins

-- Accounts connected by Google sign-in carry the Google address, how they
-- sign in (store.AuthType) and the link that pairs the mail and the calendar
-- row of one Google account (store.GoogleLink). Password accounts leave the
-- new columns at their defaults.
ALTER TABLE mail_accounts ADD COLUMN email TEXT NOT NULL DEFAULT '';
ALTER TABLE mail_accounts ADD COLUMN auth_type INTEGER NOT NULL DEFAULT 0;
ALTER TABLE mail_accounts ADD COLUMN google_link TEXT NOT NULL DEFAULT '';

ALTER TABLE calendar_accounts ADD COLUMN email TEXT NOT NULL DEFAULT '';
ALTER TABLE calendar_accounts ADD COLUMN auth_type INTEGER NOT NULL DEFAULT 0;
ALTER TABLE calendar_accounts ADD COLUMN google_link TEXT NOT NULL DEFAULT '';

-- One Google account connects at most one mail and one calendar row per
-- user; the unique indexes are what ConnectAccount upserts on. Partial so
-- password accounts (no link) are not constrained.
CREATE UNIQUE INDEX IF NOT EXISTS uq_mail_accounts_google_link
    ON mail_accounts(user_id, google_link) WHERE google_link != '';
CREATE UNIQUE INDEX IF NOT EXISTS uq_calendar_accounts_google_link
    ON calendar_accounts(user_id, google_link) WHERE google_link != '';

-- Pending sign-ins: state → verifier, user, expiry, from Start to callback.
-- state_hash is the only copy of the state, so a copy of the database does
-- not let anyone finish a sign-in.
CREATE TABLE IF NOT EXISTS google_signins (
    state_hash   TEXT PRIMARY KEY,
    user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    verifier     TEXT NOT NULL,
    redirect_uri TEXT NOT NULL,
    created_at   INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_google_signins_expires ON google_signins(expires_at);
