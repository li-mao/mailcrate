CREATE TABLE IF NOT EXISTS users (
    id TEXT PRIMARY KEY,
    username TEXT NOT NULL COLLATE NOCASE UNIQUE,
    password_hash TEXT NOT NULL,
    role TEXT NOT NULL CHECK (role IN ('admin', 'user')),
    home_node_id TEXT REFERENCES nodes(id),
    created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS batches (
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

CREATE TABLE IF NOT EXISTS mailboxes (
    id TEXT PRIMARY KEY,
    batch_id TEXT NOT NULL REFERENCES batches(id) ON DELETE CASCADE,
    node_id TEXT NOT NULL REFERENCES nodes(id),
    local_part TEXT NOT NULL COLLATE NOCASE UNIQUE,
    address TEXT NOT NULL COLLATE NOCASE UNIQUE,
    password_hash TEXT NOT NULL,
    created_at INTEGER NOT NULL
);

ALTER TABLE mailboxes ADD COLUMN password_plaintext TEXT;

ALTER TABLE activation_codes RENAME TO activation_codes_legacy;

CREATE TABLE activation_codes (
    id TEXT PRIMARY KEY,
    code_hash BLOB NOT NULL UNIQUE,
    kind TEXT NOT NULL CHECK (kind IN ('formal', 'unit')),
    disabled INTEGER NOT NULL DEFAULT 0 CHECK (disabled IN (0, 1)),
    created_at INTEGER NOT NULL,
    expires_at INTEGER,
    redeemed_by_user_id TEXT REFERENCES users(id),
    redeemed_at INTEGER,
    CHECK ((redeemed_by_user_id IS NULL) = (redeemed_at IS NULL))
);

INSERT INTO activation_codes (
    id, code_hash, kind, disabled, created_at, expires_at,
    redeemed_by_user_id, redeemed_at
)
SELECT
    id, code_hash, kind, disabled, created_at, expires_at,
    redeemed_by_user_id, redeemed_at
FROM activation_codes_legacy;

DROP TABLE activation_codes_legacy;

CREATE TABLE unit_redemptions (
    code_id TEXT PRIMARY KEY REFERENCES activation_codes(id),
    user_id TEXT NOT NULL REFERENCES users(id),
    batch_id TEXT NOT NULL REFERENCES batches(id) ON DELETE CASCADE,
    purpose TEXT NOT NULL CHECK (purpose IN ('mailbox', 'sending')),
    target_date TEXT,
    redeemed_at INTEGER NOT NULL,
    CHECK (
      (purpose = 'mailbox' AND target_date IS NULL) OR
      (purpose = 'sending' AND target_date IS NOT NULL)
    )
);
