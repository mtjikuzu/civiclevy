-- +goose Up
-- A handoff carries whether Filing flagged the assessed credit for refund
-- verification. Filing does not hold the posting.
ALTER TABLE filing.liability_handoff
    ADD COLUMN refund_verify_hold boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE filing.liability_handoff
    DROP COLUMN refund_verify_hold;
