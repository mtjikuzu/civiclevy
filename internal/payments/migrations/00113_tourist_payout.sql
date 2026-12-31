-- +goose Up
-- A validated tourist claim is paid by its configured payout mode. Recording
-- the payout keeps the amount, paying account, destination account and any
-- evidence digest; confirmation moves the claim from payout_queued to paid.
-- A bank transfer adds a tourist instruction to a payout batch instead of
-- confirming a card or cash desk payment directly.
ALTER TABLE payments.tourist_claim DROP CONSTRAINT tourist_claim_state_check;
ALTER TABLE payments.tourist_claim ADD CONSTRAINT tourist_claim_state_check
    CHECK (state IN ('issued', 'at_border', 'exit_validated', 'inspection_required',
        'rejected_border', 'expired', 'payout_queued', 'paid'));

CREATE TABLE payments.tourist_payout (
    claim                    text        PRIMARY KEY REFERENCES payments.tourist_claim(reference),
    mode                     text        NOT NULL CHECK (mode IN ('card', 'bank_transfer', 'cash_desk', 'operator')),
    amount_minor             bigint      NOT NULL CHECK (amount_minor > 0),
    paying_account           text        NOT NULL CHECK (length(btrim(paying_account)) > 0),
    payout_account_reference text        REFERENCES payments.payout_account(reference),
    evidence_sha256          text        NOT NULL DEFAULT ''
        CHECK (evidence_sha256 = '' OR evidence_sha256 ~ '^[0-9a-f]{64}$'),
    state                    text        NOT NULL CHECK (state IN ('queued', 'paid')),
    recorded_by              text        NOT NULL CHECK (length(btrim(recorded_by)) > 0),
    recorded_at              timestamptz NOT NULL,
    confirmed_at             timestamptz,
    revision                 integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    CHECK ((mode IN ('bank_transfer', 'operator')) = (payout_account_reference IS NOT NULL)),
    CHECK ((mode IN ('card', 'cash_desk')) = (length(btrim(evidence_sha256)) > 0)),
    CHECK ((state = 'paid') = (confirmed_at IS NOT NULL))
);

ALTER TABLE payments.payout_instruction
    ALTER COLUMN claim_reference DROP NOT NULL,
    ADD COLUMN tourist_claim_reference text REFERENCES payments.tourist_claim(reference),
    ADD CONSTRAINT payout_instruction_one_claim CHECK (
        (claim_reference IS NOT NULL) <> (tourist_claim_reference IS NOT NULL)
    );

CREATE UNIQUE INDEX payout_instruction_live_tourist_claim_idx
    ON payments.payout_instruction (tourist_claim_reference)
    WHERE state <> 'withdrawn' AND tourist_claim_reference IS NOT NULL;

ALTER TABLE payments.tourist_payout OWNER TO civiclevy_owner;
REVOKE ALL ON payments.tourist_payout FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.tourist_payout TO civiclevy_payments_runtime;
GRANT UPDATE (state, confirmed_at, revision) ON payments.tourist_payout TO civiclevy_payments_runtime;

-- +goose Down
DROP INDEX payments.payout_instruction_live_tourist_claim_idx;
ALTER TABLE payments.payout_instruction
    DROP CONSTRAINT payout_instruction_one_claim,
    DROP COLUMN tourist_claim_reference;
DELETE FROM payments.payout_instruction WHERE claim_reference IS NULL;
ALTER TABLE payments.payout_instruction ALTER COLUMN claim_reference SET NOT NULL;
DROP TABLE payments.tourist_payout;
UPDATE payments.tourist_claim SET state = 'exit_validated'
    WHERE state IN ('payout_queued', 'paid');
ALTER TABLE payments.tourist_claim DROP CONSTRAINT tourist_claim_state_check;
ALTER TABLE payments.tourist_claim ADD CONSTRAINT tourist_claim_state_check
    CHECK (state IN ('issued', 'at_border', 'exit_validated', 'inspection_required', 'rejected_border', 'expired'));
