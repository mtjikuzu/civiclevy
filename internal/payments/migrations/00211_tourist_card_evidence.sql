-- +goose Up
-- Card payouts reserve the receipt at insertion, before confirmation in
-- the same transaction. Existing duplicates require reconciliation.
CREATE UNIQUE INDEX tourist_payout_card_evidence_idx
    ON payments.tourist_payout (evidence_sha256)
    WHERE mode = 'card';

-- +goose Down
DROP INDEX payments.tourist_payout_card_evidence_idx;
