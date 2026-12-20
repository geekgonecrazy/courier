-- 0007_sending_identity.sql -- sending display name and send-as addresses

-- The From header's display name for mail sent from the account (empty sends
-- the address alone), and the extra addresses the account may send from
-- (aliases the provider allows), stored as a JSON array of strings.
ALTER TABLE mail_accounts ADD COLUMN display_name TEXT NOT NULL DEFAULT '';
ALTER TABLE mail_accounts ADD COLUMN send_as_addresses TEXT NOT NULL DEFAULT '[]';
