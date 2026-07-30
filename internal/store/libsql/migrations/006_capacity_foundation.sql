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
