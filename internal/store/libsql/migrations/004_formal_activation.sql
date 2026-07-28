CREATE TABLE IF NOT EXISTS activation_codes (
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

CREATE UNIQUE INDEX activation_codes_one_formal_per_user
ON activation_codes(redeemed_by_user_id)
WHERE kind = 'formal' AND redeemed_at IS NOT NULL;
