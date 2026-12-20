-- 0009_mail_message_unsubscribe.sql -- per-message List-Unsubscribe metadata

-- List-Unsubscribe metadata lives in its own small table rather than on
-- mail_messages: updating mail_messages rewrites the whole row, including its
-- raw MIME blob, which is far too expensive to do when backfilling old mail.
-- A missing row means the message's headers have not been scanned yet (rows
-- that predate this feature); the sync engine fills those in, in batches.
CREATE TABLE IF NOT EXISTS mail_message_unsubscribe (
    message_id        INTEGER PRIMARY KEY REFERENCES mail_messages(id) ON DELETE CASCADE,
    from_email        TEXT NOT NULL DEFAULT '',
    list_id           TEXT NOT NULL DEFAULT '',
    unsubscribe_json  TEXT NOT NULL DEFAULT '{}',
    available         INTEGER NOT NULL DEFAULT 0,  -- has a usable unsubscribe URI
    after_unsubscribe INTEGER NOT NULL DEFAULT 0   -- arrived after an unsubscribe
);
CREATE INDEX IF NOT EXISTS idx_mail_message_unsubscribe_available
    ON mail_message_unsubscribe(available) WHERE available = 1;
CREATE INDEX IF NOT EXISTS idx_mail_message_unsubscribe_after
    ON mail_message_unsubscribe(after_unsubscribe) WHERE after_unsubscribe = 1;
