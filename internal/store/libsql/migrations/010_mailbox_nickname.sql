-- Mailbox identity: the id column becomes the same UUID as the address local
-- part, and a nickname column is added for future display purposes.
ALTER TABLE mailboxes ADD COLUMN nickname TEXT NOT NULL DEFAULT '';
UPDATE mailboxes SET id = local_part;
