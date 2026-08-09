-- Unit-day capacity rental: mailboxes and redemption windows carry explicit
-- expiry so redeemed capacity is rented per calendar day.
ALTER TABLE mailboxes ADD COLUMN expires_at INTEGER NOT NULL DEFAULT 0;

ALTER TABLE unit_redemptions ADD COLUMN redemption_group TEXT NOT NULL DEFAULT '';
ALTER TABLE unit_redemptions ADD COLUMN start_date TEXT NOT NULL DEFAULT '';
ALTER TABLE unit_redemptions ADD COLUMN end_date TEXT NOT NULL DEFAULT '';
ALTER TABLE unit_redemptions ADD COLUMN units INTEGER NOT NULL DEFAULT 1;

UPDATE mailboxes SET expires_at = (SELECT b.expires_at FROM batches b WHERE b.id = mailboxes.batch_id);
UPDATE unit_redemptions SET redemption_group = 'legacy:' || rowid,
  start_date = COALESCE(target_date, ''),
  end_date = COALESCE(target_date, '');
