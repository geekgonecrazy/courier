-- 0005_folder_list_order.sql -- folder listings newest first by arrival date

-- Folder listings order by INTERNALDATE (internal_at), not UID: some
-- mailboxes have UIDs that do not follow arrival order (iCloud's "Business"
-- folder has its UIDs in reverse), so ordering by UID showed the oldest
-- messages first. Replace the UID index with one matching the new order.
DROP INDEX IF EXISTS idx_mail_messages_folder_list;
CREATE INDEX IF NOT EXISTS idx_mail_messages_folder_list
    ON mail_messages(folder_id, present, internal_at DESC, uid DESC);
