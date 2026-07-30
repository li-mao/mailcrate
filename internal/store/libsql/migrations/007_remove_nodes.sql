CREATE TEMP TABLE migration007_users AS
SELECT id, username, password_hash, role, created_at FROM users;

CREATE TEMP TABLE migration007_external_identities AS
SELECT id, user_id, provider, provider_subject, created_at FROM external_identities;

CREATE TEMP TABLE migration007_batches AS
SELECT id, user_id, kind, created_at, expires_at, cleaned_at FROM batches;

CREATE TEMP TABLE migration007_mailboxes AS
SELECT id, batch_id, local_part, address, password_hash, password_plaintext, created_at FROM mailboxes;

CREATE TEMP TABLE migration007_activation_codes AS
SELECT id, code_hash, kind, disabled, created_at, expires_at, redeemed_by_user_id, redeemed_at FROM activation_codes;

CREATE TEMP TABLE migration007_unit_redemptions AS
SELECT code_id, user_id, batch_id, purpose, target_date, redeemed_at FROM unit_redemptions;

CREATE TEMP TABLE migration007_audit_events AS
SELECT id, actor_user_id, action, subject_type, subject_id, metadata_json, created_at FROM audit_events;

DROP TABLE unit_redemptions;
DROP TABLE mailboxes;
DROP TABLE batches;
DROP TABLE external_identities;
DROP TABLE activation_codes;
DROP TABLE audit_events;
DROP TABLE users;
DROP TABLE nodes;

CREATE TABLE users (
    id TEXT PRIMARY KEY,
    username TEXT NOT NULL COLLATE NOCASE UNIQUE,
    password_hash TEXT NOT NULL,
    role TEXT NOT NULL CHECK (role IN ('admin', 'user')),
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
    kind TEXT NOT NULL CHECK (kind IN ('trial', 'formal')),
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL CHECK (expires_at > created_at),
    cleaned_at INTEGER,
    CHECK (expires_at <= created_at + 3196800000000000)
);

CREATE UNIQUE INDEX batches_one_uncleaned_per_user ON batches(user_id) WHERE cleaned_at IS NULL;

CREATE TABLE mailboxes (
    id TEXT PRIMARY KEY,
    batch_id TEXT NOT NULL REFERENCES batches(id) ON DELETE CASCADE,
    local_part TEXT NOT NULL COLLATE NOCASE UNIQUE,
    address TEXT NOT NULL COLLATE NOCASE UNIQUE,
    password_hash TEXT NOT NULL,
    password_plaintext TEXT,
    created_at INTEGER NOT NULL
);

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

CREATE TABLE audit_events (
    id TEXT PRIMARY KEY,
    actor_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
    action TEXT NOT NULL,
    subject_type TEXT NOT NULL,
    subject_id TEXT NOT NULL,
    metadata_json TEXT NOT NULL DEFAULT '{}',
    created_at INTEGER NOT NULL
);

INSERT INTO users (id, username, password_hash, role, created_at)
SELECT id, username, password_hash, role, created_at FROM migration007_users;

INSERT INTO external_identities (id, user_id, provider, provider_subject, created_at)
SELECT id, user_id, provider, provider_subject, created_at FROM migration007_external_identities;

INSERT INTO batches (id, user_id, kind, created_at, expires_at, cleaned_at)
SELECT id, user_id, kind, created_at, expires_at, cleaned_at FROM migration007_batches;

INSERT INTO mailboxes (id, batch_id, local_part, address, password_hash, password_plaintext, created_at)
SELECT id, batch_id, local_part, address, password_hash, password_plaintext, created_at FROM migration007_mailboxes;

INSERT INTO activation_codes (id, code_hash, kind, disabled, created_at, expires_at, redeemed_by_user_id, redeemed_at)
SELECT id, code_hash, kind, disabled, created_at, expires_at, redeemed_by_user_id, redeemed_at FROM migration007_activation_codes;

INSERT INTO unit_redemptions (code_id, user_id, batch_id, purpose, target_date, redeemed_at)
SELECT code_id, user_id, batch_id, purpose, target_date, redeemed_at FROM migration007_unit_redemptions;

INSERT INTO audit_events (id, actor_user_id, action, subject_type, subject_id, metadata_json, created_at)
SELECT id, actor_user_id, action, subject_type, subject_id, metadata_json, created_at FROM migration007_audit_events;

DROP TABLE migration007_users;
DROP TABLE migration007_external_identities;
DROP TABLE migration007_batches;
DROP TABLE migration007_mailboxes;
DROP TABLE migration007_activation_codes;
DROP TABLE migration007_unit_redemptions;
DROP TABLE migration007_audit_events;
