-- +goose Up
ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_state_check,
    DROP CONSTRAINT refund_claim_approved_by_system_check,
    DROP CONSTRAINT refund_claim_check2,
    ADD COLUMN net_residual_minor bigint CHECK (net_residual_minor BETWEEN 0 AND amount_minor),
    ADD COLUMN voucher_number text CHECK (length(btrim(voucher_number)) > 0),
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN
        ('submitted', 'verifying', 'reserved', 'refused', 'pending_approval', 'approved',
         'withdrawn', 'rejected', 'settled_by_set_off', 'awaiting_funding')
        OR (state = 'carried_forward' AND intake = 'assessment')),
    ADD CONSTRAINT refund_claim_approved_by_system_check CHECK (
        NOT approved_by_system OR state IN ('approved', 'settled_by_set_off', 'awaiting_funding')),
    ADD CONSTRAINT refund_claim_refusal_check CHECK (
        state = 'pending_approval' OR (state = 'refused') = (refusal_reason IS NOT NULL)),
    ADD CONSTRAINT refund_claim_settlement_check CHECK (
        (voucher_number IS NOT NULL) = (net_residual_minor IS NOT NULL)
        AND (state IN ('settled_by_set_off', 'awaiting_funding')) = (net_residual_minor IS NOT NULL)
        AND (state = 'settled_by_set_off') = (net_residual_minor IS NOT DISTINCT FROM 0));

DROP INDEX payments.refund_claim_open_taxpayer_idx;
CREATE UNIQUE INDEX refund_claim_open_taxpayer_idx ON payments.refund_claim(taxpayer)
    WHERE state IN ('submitted', 'verifying', 'reserved', 'pending_approval', 'approved', 'awaiting_funding')
        OR cancellation_pending;
GRANT UPDATE (net_residual_minor, voucher_number) ON payments.refund_claim TO civiclevy_payments_runtime;

CREATE TABLE payments.refund_set_off (
    claim_reference text NOT NULL REFERENCES payments.refund_claim(reference),
    line_number integer NOT NULL CHECK (line_number > 0),
    liability_reference text NOT NULL CHECK (length(btrim(liability_reference)) > 0),
    amount_minor bigint NOT NULL CHECK (amount_minor > 0),
    PRIMARY KEY (claim_reference, line_number),
    UNIQUE (claim_reference, liability_reference)
);

-- A refusal starts a new approval attempt. Retain the event identity so
-- a redelivery cannot refuse a later approval of the same claim.
CREATE TABLE payments.refund_approval_refusal (
    claim_reference text NOT NULL REFERENCES payments.refund_claim(reference),
    claim_revision integer NOT NULL CHECK (claim_revision > 0),
    event_id text NOT NULL UNIQUE CHECK (length(btrim(event_id)) > 0),
    PRIMARY KEY (claim_reference, claim_revision)
);

ALTER TABLE payments.refund_set_off OWNER TO civiclevy_owner;
ALTER TABLE payments.refund_approval_refusal OWNER TO civiclevy_owner;
REVOKE ALL ON payments.refund_set_off, payments.refund_approval_refusal
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.refund_set_off, payments.refund_approval_refusal TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.refund_approval_refusal;
DROP TABLE payments.refund_set_off;
DROP INDEX payments.refund_claim_open_taxpayer_idx;
CREATE UNIQUE INDEX refund_claim_open_taxpayer_idx ON payments.refund_claim(taxpayer)
    WHERE state IN ('submitted', 'verifying', 'reserved', 'pending_approval', 'approved') OR cancellation_pending;
ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_settlement_check,
    DROP CONSTRAINT refund_claim_refusal_check,
    DROP CONSTRAINT refund_claim_state_check,
    DROP CONSTRAINT refund_claim_approved_by_system_check,
    DROP COLUMN voucher_number,
    DROP COLUMN net_residual_minor,
    ADD CONSTRAINT refund_claim_check2 CHECK ((state = 'refused') = (refusal_reason IS NOT NULL)),
    ADD CONSTRAINT refund_claim_approved_by_system_check CHECK (NOT approved_by_system OR state = 'approved'),
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN
        ('submitted', 'verifying', 'reserved', 'refused', 'pending_approval', 'approved', 'withdrawn', 'rejected')
        OR (state = 'carried_forward' AND intake = 'assessment'));
