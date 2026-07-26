CREATE TABLE nodes (
    id TEXT PRIMARY KEY,
    smtp_hostname TEXT NOT NULL,
    imap_hostname TEXT NOT NULL,
    mailbox_capacity INTEGER NOT NULL CHECK (mailbox_capacity > 0),
    accepting_assignments INTEGER NOT NULL DEFAULT 1 CHECK (accepting_assignments IN (0, 1)),
    created_at INTEGER NOT NULL
);

CREATE TABLE users (
    id TEXT PRIMARY KEY,
    username TEXT NOT NULL COLLATE NOCASE UNIQUE,
    password_hash TEXT NOT NULL,
    role TEXT NOT NULL CHECK (role IN ('admin', 'user')),
    home_node_id TEXT REFERENCES nodes(id),
    created_at INTEGER NOT NULL
);

CREATE TABLE external_identities (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider TEXT NOT NULL,
    provider_subject TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    UNIQUE (provider, provider_subject)
);

CREATE TABLE batches (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    node_id TEXT NOT NULL REFERENCES nodes(id),
    kind TEXT NOT NULL CHECK (kind IN ('trial', 'formal')),
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL CHECK (expires_at > created_at),
    extension_count INTEGER NOT NULL DEFAULT 0 CHECK (extension_count BETWEEN 0 AND 2),
    cleaned_at INTEGER,
    CHECK (expires_at <= created_at + 3196800000000000)
);

CREATE UNIQUE INDEX batches_one_uncleaned_per_user ON batches(user_id) WHERE cleaned_at IS NULL;

CREATE TABLE mailboxes (
    id TEXT PRIMARY KEY,
    batch_id TEXT NOT NULL REFERENCES batches(id) ON DELETE CASCADE,
    node_id TEXT NOT NULL REFERENCES nodes(id),
    local_part TEXT NOT NULL COLLATE NOCASE UNIQUE,
    address TEXT NOT NULL COLLATE NOCASE UNIQUE,
    password_hash TEXT NOT NULL,
    created_at INTEGER NOT NULL
);

CREATE TABLE activation_codes (
    id TEXT PRIMARY KEY,
    code_hash BLOB NOT NULL UNIQUE,
    kind TEXT NOT NULL CHECK (kind IN ('formal', 'extension')),
    disabled INTEGER NOT NULL DEFAULT 0 CHECK (disabled IN (0, 1)),
    created_at INTEGER NOT NULL,
    expires_at INTEGER,
    redeemed_by_user_id TEXT REFERENCES users(id),
    redeemed_at INTEGER,
    CHECK ((redeemed_by_user_id IS NULL) = (redeemed_at IS NULL))
);

CREATE TABLE audit_events (
    id TEXT PRIMARY KEY,
    actor_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
    action TEXT NOT NULL,
    subject_type TEXT NOT NULL,
    subject_id TEXT NOT NULL,
    metadata_json TEXT NOT NULL DEFAULT '{}',
    created_at INTEGER NOT NULL
);
