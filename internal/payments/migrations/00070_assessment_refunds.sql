-- +goose Up
ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_state_check,
    ADD CONSTRAINT refund_claim_state_check CHECK (
        state IN ('submitted', 'verifying', 'reserved', 'refused', 'pending_approval', 'approved', 'withdrawn', 'rejected')
        OR (state = 'carried_forward' AND intake = 'assessment')
    );

-- A repeated scan of the same small balance must not create another claim.
CREATE UNIQUE INDEX refund_claim_carried_balance_idx
    ON payments.refund_claim (account_reference, amount_minor)
    WHERE state = 'carried_forward';

-- +goose Down
DROP INDEX payments.refund_claim_carried_balance_idx;
ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_state_check,
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN ('submitted', 'verifying', 'reserved', 'refused', 'pending_approval', 'approved', 'withdrawn', 'rejected'));
