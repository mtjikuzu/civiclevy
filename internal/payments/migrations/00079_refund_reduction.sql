-- +goose Up
ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_state_check,
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN
        ('submitted', 'verifying', 'reserved', 'refused', 'pending_approval', 'reducing', 'approved',
         'withdrawn', 'rejected', 'settled_by_set_off', 'awaiting_funding', 'offsetting')
        OR (state = 'carried_forward' AND intake = 'assessment'));

DROP INDEX payments.refund_claim_open_taxpayer_idx;
CREATE UNIQUE INDEX refund_claim_open_taxpayer_idx ON payments.refund_claim(taxpayer)
    WHERE state IN ('submitted', 'verifying', 'reserved', 'pending_approval', 'reducing', 'approved', 'awaiting_funding', 'offsetting')
        OR cancellation_pending;
GRANT UPDATE (amount_minor) ON payments.refund_claim TO civiclevy_payments_runtime;

-- The instruction identifies which immutable decision the ledger answered.
ALTER TABLE payments.refund_claim_decision
    DROP CONSTRAINT refund_claim_decision_decision_check,
    ADD COLUMN amount_minor bigint CHECK (amount_minor > 0),
    ADD COLUMN instruction_id bigint UNIQUE REFERENCES payments.instruction(id),
    ADD CONSTRAINT refund_claim_decision_decision_check CHECK (decision IN
        ('recommend', 'approve', 'reduce', 'reject', 'return_for_information')),
    ADD CONSTRAINT refund_claim_decision_reduction_check CHECK (
        (decision = 'reduce') = (amount_minor IS NOT NULL)
        AND (decision = 'reduce') = (instruction_id IS NOT NULL));

ALTER TABLE payments.refund_reservation ADD COLUMN amount_minor bigint CHECK (amount_minor > 0);
UPDATE payments.refund_reservation r SET amount_minor = c.amount_minor
    FROM payments.refund_claim c WHERE c.reference = r.claim_reference;
ALTER TABLE payments.refund_reservation ALTER COLUMN amount_minor SET NOT NULL;

ALTER TABLE payments.refund_approval_refusal
    ADD COLUMN message text NOT NULL DEFAULT 'refund_approved'
    CHECK (message IN ('refund_approved', 'refund_reservation_reduced'));

-- +goose Down
ALTER TABLE payments.refund_approval_refusal DROP COLUMN message;
ALTER TABLE payments.refund_reservation DROP COLUMN amount_minor;
ALTER TABLE payments.refund_claim_decision
    DROP CONSTRAINT refund_claim_decision_reduction_check,
    DROP CONSTRAINT refund_claim_decision_decision_check,
    DROP COLUMN instruction_id,
    DROP COLUMN amount_minor,
    ADD CONSTRAINT refund_claim_decision_decision_check CHECK (decision IN
        ('recommend', 'approve', 'reject', 'return_for_information'));

REVOKE UPDATE (amount_minor) ON payments.refund_claim FROM civiclevy_payments_runtime;
DROP INDEX payments.refund_claim_open_taxpayer_idx;
CREATE UNIQUE INDEX refund_claim_open_taxpayer_idx ON payments.refund_claim(taxpayer)
    WHERE state IN ('submitted', 'verifying', 'reserved', 'pending_approval', 'approved', 'awaiting_funding', 'offsetting')
        OR cancellation_pending;
ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_state_check,
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN
        ('submitted', 'verifying', 'reserved', 'refused', 'pending_approval', 'approved',
         'withdrawn', 'rejected', 'settled_by_set_off', 'awaiting_funding', 'offsetting')
        OR (state = 'carried_forward' AND intake = 'assessment'));
