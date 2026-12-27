-- +goose Up
-- A verification hold targets the grant, even when other credits share
-- the account. It has no effect on liability accrual or collection.
ALTER TABLE accounting.hold
    ADD COLUMN credit_id bigint,
    ADD CONSTRAINT hold_credit_owner FOREIGN KEY (credit_id, account_id)
        REFERENCES accounting.credit (id, account_id),
    ADD CONSTRAINT hold_credit_scope CHECK (credit_id IS NULL OR
        (kind = 'refund_verify' AND liability_id IS NULL AND amount_minor IS NULL
         AND NOT stops_interest AND NOT stops_penalty AND NOT stops_collection));
CREATE UNIQUE INDEX hold_credit ON accounting.hold (credit_id) WHERE credit_id IS NOT NULL;

-- +goose Down
ALTER TABLE accounting.hold DROP COLUMN credit_id;
