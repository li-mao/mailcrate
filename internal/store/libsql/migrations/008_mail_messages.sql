CREATE TABLE messages (
    id TEXT PRIMARY KEY,
    batch_id TEXT NOT NULL REFERENCES batches(id) ON DELETE CASCADE,
    sender_address TEXT NOT NULL,
    raw_message BLOB NOT NULL,
    created_at INTEGER NOT NULL
);

CREATE TABLE mailbox_messages (
    mailbox_id TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
    message_id TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    folder TEXT NOT NULL CHECK (folder IN ('INBOX', 'Sent', 'Trash')),
    uid INTEGER NOT NULL CHECK (uid > 0),
    flags TEXT NOT NULL DEFAULT '',
    internal_date INTEGER NOT NULL,
    PRIMARY KEY (mailbox_id, folder, uid),
    UNIQUE (mailbox_id, folder, message_id)
);

CREATE INDEX mailbox_messages_lookup ON mailbox_messages(mailbox_id, folder, uid);
