-- Custom capacity version: formal and custom batches carry explicit mailbox
-- units and total sending units. Custom is represented as kind='formal' with
-- custom=1 so the existing kind CHECK does not need a table rebuild.
ALTER TABLE batches ADD COLUMN custom INTEGER NOT NULL DEFAULT 0 CHECK (custom IN (0, 1));

ALTER TABLE batches ADD COLUMN mailbox_units INTEGER NOT NULL DEFAULT 0 CHECK (mailbox_units BETWEEN 0 AND 99);

ALTER TABLE batches ADD COLUMN sending_units INTEGER NOT NULL DEFAULT 1 CHECK (sending_units BETWEEN 1 AND 2);

UPDATE batches SET mailbox_units = 1 WHERE kind = 'formal';

ALTER TABLE activation_codes ADD COLUMN redeemed_batch_id TEXT REFERENCES batches(id) ON DELETE SET NULL;
