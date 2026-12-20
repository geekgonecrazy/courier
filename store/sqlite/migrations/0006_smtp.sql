-- 0006_smtp.sql -- outgoing mail (SMTP) settings per mail account

-- SMTP server used when sending from the web UI. Empty/zero values mean the
-- settings are derived from the IMAP host (see core/mailsend.ResolveSettings):
-- existing accounts keep working without being edited.
ALTER TABLE mail_accounts ADD COLUMN smtp_host TEXT NOT NULL DEFAULT '';
ALTER TABLE mail_accounts ADD COLUMN smtp_port INTEGER NOT NULL DEFAULT 0;
ALTER TABLE mail_accounts ADD COLUMN smtp_tls_mode INTEGER NOT NULL DEFAULT 0;
