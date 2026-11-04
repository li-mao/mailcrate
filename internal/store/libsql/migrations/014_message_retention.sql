-- Fixed 168-hour message retention. The cleanup worker deletes by created_at,
-- so this index keeps the periodic DELETE bounded to expired rows.
CREATE INDEX IF NOT EXISTS messages_created_at ON messages(created_at);
