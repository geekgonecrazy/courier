-- 0002_mail.sql -- IMAP accounts, folders, synced messages + full-text search

-- Mail accounts. password_enc is AES-256-GCM ciphertext (see core/secret) and
-- never leaves the store unencrypted.
CREATE TABLE IF NOT EXISTS mail_accounts (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id           INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    label             TEXT NOT NULL,
    imap_host         TEXT NOT NULL,
    imap_port         INTEGER NOT NULL,
    tls_mode          INTEGER NOT NULL DEFAULT 1,   -- mail.v1.TlsMode value
    username          TEXT NOT NULL,
    password_enc      TEXT NOT NULL,
    enabled           INTEGER NOT NULL DEFAULT 1,
    initial_sync_done INTEGER NOT NULL DEFAULT 0,  -- every folder has had its first fetch
    syncing           INTEGER NOT NULL DEFAULT 0,  -- a sync pass is running
    last_sync_at      INTEGER,                      -- end of the last sync attempt
    last_error        TEXT NOT NULL DEFAULT '',     -- empty when the last attempt succeeded
    created_at        INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_mail_accounts_user ON mail_accounts(user_id);

-- Folders (mailboxes) as the server reports them. name is the full path.
-- Sync bookkeeping lives here: UIDVALIDITY guards UID reuse, highest_uid and
-- highest_modseq make polling cheap. A folder missing from LIST keeps its row
-- (and cached messages) with present = 0 until it reappears or is removed by
-- the user deleting the account.
CREATE TABLE IF NOT EXISTS mail_folders (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id      INTEGER NOT NULL REFERENCES mail_accounts(id) ON DELETE CASCADE,
    name            TEXT NOT NULL,
    delimiter       TEXT NOT NULL DEFAULT '/',
    kind            INTEGER NOT NULL DEFAULT 0,   -- mail.v1.MailFolderKind value
    present         INTEGER NOT NULL DEFAULT 1,
    uid_validity    INTEGER NOT NULL DEFAULT 0,
    highest_uid     INTEGER NOT NULL DEFAULT 0,
    highest_modseq  INTEGER NOT NULL DEFAULT 0,   -- CONDSTORE; 0 when unsupported
    backfill_done   INTEGER NOT NULL DEFAULT 0,  -- no older messages left to fetch
    last_sync_at    INTEGER,
    created_at      INTEGER NOT NULL,
    UNIQUE(account_id, name)
);

-- Synced messages. (folder_id, uid_validity, uid) identifies a message on the
-- server: when UIDVALIDITY changes the same UID means a different message,
-- and old rows are kept with present = 0 instead of being reused.
-- Messages moved or deleted upstream keep their row with present = 0 too.
CREATE TABLE IF NOT EXISTS mail_messages (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id      INTEGER NOT NULL REFERENCES mail_accounts(id) ON DELETE CASCADE,
    folder_id       INTEGER NOT NULL REFERENCES mail_folders(id) ON DELETE CASCADE,
    uid_validity    INTEGER NOT NULL,
    uid             INTEGER NOT NULL,
    message_id      TEXT NOT NULL DEFAULT '',
    subject         TEXT NOT NULL DEFAULT '',
    from_json       TEXT NOT NULL DEFAULT '',      -- JSON store.MailAddress
    to_json         TEXT NOT NULL DEFAULT '[]',    -- JSON []store.MailAddress
    cc_json         TEXT NOT NULL DEFAULT '[]',
    participants    TEXT NOT NULL DEFAULT '',      -- names + addresses, for search
    sent_at         INTEGER,                      -- Date header
    internal_at     INTEGER NOT NULL,             -- IMAP INTERNALDATE
    size            INTEGER NOT NULL DEFAULT 0,
    seen            INTEGER NOT NULL DEFAULT 0,
    flagged         INTEGER NOT NULL DEFAULT 0,
    draft           INTEGER NOT NULL DEFAULT 0,
    answered        INTEGER NOT NULL DEFAULT 0,
    attachments_json TEXT NOT NULL DEFAULT '[]',  -- JSON []store.MailAttachment
    preview         TEXT NOT NULL DEFAULT '',
    body_text       TEXT NOT NULL DEFAULT '',
    body_html       TEXT NOT NULL DEFAULT '',
    raw             BLOB NOT NULL DEFAULT X'',    -- full MIME message
    sha256          TEXT NOT NULL DEFAULT '',
    present         INTEGER NOT NULL DEFAULT 1,
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL,
    UNIQUE(folder_id, uid_validity, uid)
);
CREATE INDEX IF NOT EXISTS idx_mail_messages_folder_list
    ON mail_messages(folder_id, present, uid DESC);
CREATE INDEX IF NOT EXISTS idx_mail_messages_account ON mail_messages(account_id, present);

-- Full-text search over subject, participants and the plain-text body.
-- External-content table: the text lives in mail_messages and these triggers
-- keep the index in step.
CREATE VIRTUAL TABLE IF NOT EXISTS mail_fts USING fts5(
    subject,
    participants,
    body,
    content='mail_messages',
    content_rowid='id',
    tokenize='porter unicode61'
);

CREATE TRIGGER IF NOT EXISTS mail_messages_fts_ai AFTER INSERT ON mail_messages BEGIN
    INSERT INTO mail_fts(rowid, subject, participants, body)
    VALUES (new.id, new.subject, new.participants, new.body_text);
END;

CREATE TRIGGER IF NOT EXISTS mail_messages_fts_ad AFTER DELETE ON mail_messages BEGIN
    INSERT INTO mail_fts(mail_fts, rowid, subject, participants, body)
    VALUES ('delete', old.id, old.subject, old.participants, old.body_text);
END;

-- Only re-index when searchable text changes (flag updates skip this).
CREATE TRIGGER IF NOT EXISTS mail_messages_fts_au AFTER UPDATE ON mail_messages
WHEN new.subject IS NOT old.subject
  OR new.participants IS NOT old.participants
  OR new.body_text IS NOT old.body_text
BEGIN
    INSERT INTO mail_fts(mail_fts, rowid, subject, participants, body)
    VALUES ('delete', old.id, old.subject, old.participants, old.body_text);
    INSERT INTO mail_fts(rowid, subject, participants, body)
    VALUES (new.id, new.subject, new.participants, new.body_text);
END;
