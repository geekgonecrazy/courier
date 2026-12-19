-- 0003_calendar.sql -- CalDAV accounts, calendars, synced events

CREATE TABLE IF NOT EXISTS calendar_accounts (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    label         TEXT NOT NULL,
    url           TEXT NOT NULL,                   -- CalDAV endpoint
    username      TEXT NOT NULL,
    password_enc  TEXT NOT NULL,                   -- AES-256-GCM ciphertext
    enabled       INTEGER NOT NULL DEFAULT 1,
    syncing       INTEGER NOT NULL DEFAULT 0,
    last_sync_at  INTEGER,
    last_error    TEXT NOT NULL DEFAULT '',
    created_at    INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_calendar_accounts_user ON calendar_accounts(user_id);

-- Calendar collections discovered in the account's calendar home set. path is
-- relative to the account URL. sync_token is the RFC 6578 token for
-- incremental syncs (empty until the first sync-collection succeeds).
CREATE TABLE IF NOT EXISTS calendars (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id    INTEGER NOT NULL REFERENCES calendar_accounts(id) ON DELETE CASCADE,
    path          TEXT NOT NULL,
    name          TEXT NOT NULL DEFAULT '',
    description   TEXT NOT NULL DEFAULT '',
    color         TEXT NOT NULL DEFAULT '',
    sync_token    TEXT NOT NULL DEFAULT '',
    last_sync_at  INTEGER,
    created_at    INTEGER NOT NULL,
    UNIQUE(account_id, path)
);

-- Events (VEVENT resources). start_at/end_at are unix seconds: instants for
-- timed events, midnight UTC of the (exclusive end) date for all-day events.
-- *_tz keep the TZID so the wall-clock time can be shown; empty for floating
-- and all-day values.
CREATE TABLE IF NOT EXISTS calendar_events (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id       INTEGER NOT NULL REFERENCES calendar_accounts(id) ON DELETE CASCADE,
    calendar_id      INTEGER NOT NULL REFERENCES calendars(id) ON DELETE CASCADE,
    uid              TEXT NOT NULL,
    -- RECURRENCE-ID of an override instance (iCalendar value), empty for the
    -- master event: a recurring event and its exceptions share a UID.
    recurrence_id    TEXT NOT NULL DEFAULT '',
    -- URL path of the resource the event came from; one resource can hold
    -- the master event and its overrides.
    path             TEXT NOT NULL DEFAULT '',
    summary          TEXT NOT NULL DEFAULT '',
    start_at         INTEGER NOT NULL,
    end_at           INTEGER,
    start_tz         TEXT NOT NULL DEFAULT '',
    end_tz           TEXT NOT NULL DEFAULT '',
    all_day          INTEGER NOT NULL DEFAULT 0,
    location         TEXT NOT NULL DEFAULT '',
    description      TEXT NOT NULL DEFAULT '',
    recurrence_rule  TEXT NOT NULL DEFAULT '',
    ical             TEXT NOT NULL DEFAULT '',    -- raw iCalendar text
    etag             TEXT NOT NULL DEFAULT '',    -- ETag at last sync, if any
    updated_at       INTEGER NOT NULL,
    UNIQUE(calendar_id, uid, recurrence_id)
);
CREATE INDEX IF NOT EXISTS idx_calendar_events_calendar_start
    ON calendar_events(calendar_id, start_at);
