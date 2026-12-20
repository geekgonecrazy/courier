-- 0008_mail_unsubscribe.sql -- tracked unsubscribe requests

-- One row per unsubscribe request the user made from a message. Rows are kept
-- as a history even when the source message or account is deleted.
CREATE TABLE IF NOT EXISTS mail_unsubscribes (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id           INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    source_account_id INTEGER REFERENCES mail_accounts(id) ON DELETE SET NULL,
    source_message_id INTEGER REFERENCES mail_messages(id) ON DELETE SET NULL,
    list_id           TEXT NOT NULL DEFAULT '',
    sender_email      TEXT NOT NULL DEFAULT '',
    sender_name       TEXT NOT NULL DEFAULT '',
    subject           TEXT NOT NULL DEFAULT '',
    method            TEXT NOT NULL,             -- one_click | http | mailto
    target            TEXT NOT NULL,             -- URI or mailto address acted on
    status            TEXT NOT NULL,             -- pending | succeeded | failed
    error             TEXT NOT NULL DEFAULT '',
    requested_at      INTEGER NOT NULL,
    completed_at      INTEGER
);
CREATE INDEX IF NOT EXISTS idx_mail_unsubscribes_user
    ON mail_unsubscribes(user_id, requested_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_mail_unsubscribes_list
    ON mail_unsubscribes(user_id, list_id, status);
CREATE INDEX IF NOT EXISTS idx_mail_unsubscribes_sender
    ON mail_unsubscribes(user_id, sender_email, status);
