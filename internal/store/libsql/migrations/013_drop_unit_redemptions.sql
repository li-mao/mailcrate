-- The additive unit-day redemption model is obsolete.
-- Custom capacity now lives on the batch and consumed unit codes are bound
-- through activation_codes.redeemed_batch_id.
DROP TABLE IF EXISTS unit_redemptions;
