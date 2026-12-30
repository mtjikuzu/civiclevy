-- +goose Up
-- A treasury officer records that funds are available for refund claims that
-- are awaiting funding. Each funded claim moves to queued and keeps its net
-- residual so the payout can follow.
ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_state_check,
    DROP CONSTRAINT refund_claim_approved_by_system_check,
    DROP CONSTRAINT refund_claim_settlement_check,
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN
        ('submitted', 'verifying', 'reserved', 'refused', 'pending_approval', 'reducing', 'approved',
         'withdrawn', 'rejected', 'settled_by_set_off', 'awaiting_funding', 'offsetting', 'queued')
        OR (state = 'carried_forward' AND intake = 'assessment')),
    ADD CONSTRAINT refund_claim_approved_by_system_check CHECK (
        NOT approved_by_system OR state IN ('approved', 'settled_by_set_off', 'awaiting_funding', 'offsetting', 'queued')),
    ADD CONSTRAINT refund_claim_settlement_check CHECK (
        (voucher_number IS NOT NULL) = (net_residual_minor IS NOT NULL)
        AND (state IN ('settled_by_set_off', 'awaiting_funding', 'offsetting', 'queued')) = (net_residual_minor IS NOT NULL)
        AND (state = 'settled_by_set_off') = (net_residual_minor IS NOT DISTINCT FROM 0));

DROP INDEX payments.refund_claim_open_taxpayer_idx;
CREATE UNIQUE INDEX refund_claim_open_taxpayer_idx ON payments.refund_claim(taxpayer)
    WHERE state IN ('submitted', 'verifying', 'reserved', 'pending_approval', 'reducing', 'approved', 'awaiting_funding', 'offsetting', 'queued')
        OR cancellation_pending;

CREATE SEQUENCE payments.refund_funding_reference_seq;
ALTER SEQUENCE payments.refund_funding_reference_seq OWNER TO civiclevy_owner;
GRANT USAGE ON SEQUENCE payments.refund_funding_reference_seq TO civiclevy_payments_runtime;

CREATE TABLE payments.refund_funding (
    reference           text PRIMARY KEY CHECK (length(btrim(reference)) > 0),
    total_minor         bigint NOT NULL CHECK (total_minor > 0),
    currency            text NOT NULL CHECK (length(btrim(currency)) > 0),
    fractional_digits   integer NOT NULL CHECK (fractional_digits >= 0),
    recorded_by         text NOT NULL CHECK (length(btrim(recorded_by)) > 0),
    recorded_at         timestamptz NOT NULL
);

CREATE TABLE payments.refund_funding_claim (
    funding_reference text NOT NULL REFERENCES payments.refund_funding(reference),
    line_number integer NOT NULL CHECK (line_number > 0),
    claim_reference text NOT NULL UNIQUE REFERENCES payments.refund_claim(reference),
    amount_minor bigint NOT NULL CHECK (amount_minor > 0),
    PRIMARY KEY (funding_reference, line_number)
);

ALTER TABLE payments.refund_funding OWNER TO civiclevy_owner;
ALTER TABLE payments.refund_funding_claim OWNER TO civiclevy_owner;
REVOKE ALL ON payments.refund_funding, payments.refund_funding_claim
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.refund_funding, payments.refund_funding_claim TO civiclevy_payments_runtime;

-- +goose Down
UPDATE payments.refund_claim SET state = 'awaiting_funding' WHERE state = 'queued';
DROP TABLE payments.refund_funding_claim;
DROP TABLE payments.refund_funding;
DROP SEQUENCE payments.refund_funding_reference_seq;
DROP INDEX payments.refund_claim_open_taxpayer_idx;
CREATE UNIQUE INDEX refund_claim_open_taxpayer_idx ON payments.refund_claim(taxpayer)
    WHERE state IN ('submitted', 'verifying', 'reserved', 'pending_approval', 'reducing', 'approved', 'awaiting_funding', 'offsetting')
        OR cancellation_pending;
ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_settlement_check,
    DROP CONSTRAINT refund_claim_approved_by_system_check,
    DROP CONSTRAINT refund_claim_state_check,
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN
        ('submitted', 'verifying', 'reserved', 'refused', 'pending_approval', 'reducing', 'approved',
         'withdrawn', 'rejected', 'settled_by_set_off', 'awaiting_funding', 'offsetting')
        OR (state = 'carried_forward' AND intake = 'assessment')),
    ADD CONSTRAINT refund_claim_approved_by_system_check CHECK (
        NOT approved_by_system OR state IN ('approved', 'settled_by_set_off', 'awaiting_funding', 'offsetting')),
    ADD CONSTRAINT refund_claim_settlement_check CHECK (
        (voucher_number IS NOT NULL) = (net_residual_minor IS NOT NULL)
        AND (state IN ('settled_by_set_off', 'awaiting_funding', 'offsetting')) = (net_residual_minor IS NOT NULL)
        AND (state = 'settled_by_set_off') = (net_residual_minor IS NOT DISTINCT FROM 0));
