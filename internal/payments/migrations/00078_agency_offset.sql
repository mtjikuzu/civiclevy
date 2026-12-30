-- +goose Up
ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_state_check,
    DROP CONSTRAINT refund_claim_approved_by_system_check,
    DROP CONSTRAINT refund_claim_settlement_check,
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN
        ('submitted', 'verifying', 'reserved', 'refused', 'pending_approval', 'approved',
         'withdrawn', 'rejected', 'settled_by_set_off', 'awaiting_funding', 'offsetting')
        OR (state = 'carried_forward' AND intake = 'assessment')),
    ADD CONSTRAINT refund_claim_approved_by_system_check CHECK (
        NOT approved_by_system OR state IN ('approved', 'settled_by_set_off', 'awaiting_funding', 'offsetting')),
    ADD CONSTRAINT refund_claim_settlement_check CHECK (
        (voucher_number IS NOT NULL) = (net_residual_minor IS NOT NULL)
        AND (state IN ('settled_by_set_off', 'awaiting_funding', 'offsetting')) = (net_residual_minor IS NOT NULL)
        AND (state = 'settled_by_set_off') = (net_residual_minor IS NOT DISTINCT FROM 0));

DROP INDEX payments.refund_claim_open_taxpayer_idx;
CREATE UNIQUE INDEX refund_claim_open_taxpayer_idx ON payments.refund_claim(taxpayer)
    WHERE state IN ('submitted', 'verifying', 'reserved', 'pending_approval', 'approved', 'awaiting_funding', 'offsetting')
        OR cancellation_pending;

ALTER TABLE payments.agency_claim
    DROP CONSTRAINT agency_claim_amount_outstanding_minor_check,
    ADD CONSTRAINT agency_claim_amount_outstanding_minor_check CHECK (
        amount_outstanding_minor >= 0 AND (state = 'satisfied') = (amount_outstanding_minor = 0));

-- Pin the ordered allocation when sending instructions. Only a ledger reply
-- sets applied_at and reduces the corresponding agency balance.
CREATE TABLE payments.agency_offset (
    refund_reference text NOT NULL REFERENCES payments.refund_claim(reference),
    agency_claim_reference text NOT NULL REFERENCES payments.agency_claim(reference),
    instruction_id bigint NOT NULL UNIQUE REFERENCES payments.instruction(id),
    amount_minor bigint NOT NULL CHECK (amount_minor > 0),
    applied_at timestamptz,
    PRIMARY KEY (refund_reference, agency_claim_reference)
);
CREATE INDEX agency_offset_claim_idx ON payments.agency_offset(agency_claim_reference);
ALTER TABLE payments.agency_offset OWNER TO civiclevy_owner;
REVOKE ALL ON payments.agency_offset FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT, UPDATE (applied_at) ON payments.agency_offset TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.agency_offset;
ALTER TABLE payments.agency_claim
    DROP CONSTRAINT agency_claim_amount_outstanding_minor_check,
    ADD CONSTRAINT agency_claim_amount_outstanding_minor_check CHECK (amount_outstanding_minor > 0);
DROP INDEX payments.refund_claim_open_taxpayer_idx;
CREATE UNIQUE INDEX refund_claim_open_taxpayer_idx ON payments.refund_claim(taxpayer)
    WHERE state IN ('submitted', 'verifying', 'reserved', 'pending_approval', 'approved', 'awaiting_funding')
        OR cancellation_pending;
ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_state_check,
    DROP CONSTRAINT refund_claim_approved_by_system_check,
    DROP CONSTRAINT refund_claim_settlement_check,
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN
        ('submitted', 'verifying', 'reserved', 'refused', 'pending_approval', 'approved',
         'withdrawn', 'rejected', 'settled_by_set_off', 'awaiting_funding')
        OR (state = 'carried_forward' AND intake = 'assessment')),
    ADD CONSTRAINT refund_claim_approved_by_system_check CHECK (
        NOT approved_by_system OR state IN ('approved', 'settled_by_set_off', 'awaiting_funding')),
    ADD CONSTRAINT refund_claim_settlement_check CHECK (
        (voucher_number IS NOT NULL) = (net_residual_minor IS NOT NULL)
        AND (state IN ('settled_by_set_off', 'awaiting_funding')) = (net_residual_minor IS NOT NULL)
        AND (state = 'settled_by_set_off') = (net_residual_minor IS NOT DISTINCT FROM 0));
