-- +goose Up
ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_state_check,
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN
        ('submitted', 'verifying', 'reserved', 'refused',
         'pending_approval', 'approved', 'withdrawn', 'rejected')),
    ADD COLUMN cancellation_pending boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT refund_claim_cancellation_pending_check
        CHECK (NOT cancellation_pending OR state IN ('withdrawn', 'rejected'));

DROP INDEX payments.refund_claim_open_taxpayer_idx;
CREATE UNIQUE INDEX refund_claim_open_taxpayer_idx ON payments.refund_claim(taxpayer)
    WHERE state IN ('submitted', 'verifying', 'reserved', 'pending_approval', 'approved')
        OR cancellation_pending;
GRANT UPDATE (cancellation_pending) ON payments.refund_claim TO civiclevy_payments_runtime;

-- A credit can be verified again after the claim waiting on it closes.
ALTER TABLE payments.refund_verification DROP CONSTRAINT refund_verification_pkey;
CREATE UNIQUE INDEX refund_verification_open_credit_idx
    ON payments.refund_verification(credit_reference) WHERE state = 'open';

-- +goose Down
DROP INDEX payments.refund_verification_open_credit_idx;
ALTER TABLE payments.refund_verification
    ADD CONSTRAINT refund_verification_pkey PRIMARY KEY (credit_reference);
REVOKE UPDATE (cancellation_pending) ON payments.refund_claim FROM civiclevy_payments_runtime;
DROP INDEX payments.refund_claim_open_taxpayer_idx;
CREATE UNIQUE INDEX refund_claim_open_taxpayer_idx ON payments.refund_claim(taxpayer)
    WHERE state IN ('submitted', 'verifying', 'reserved', 'pending_approval', 'approved');
ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_cancellation_pending_check,
    DROP CONSTRAINT refund_claim_state_check,
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN
        ('submitted', 'verifying', 'reserved', 'refused', 'pending_approval', 'approved')),
    DROP COLUMN cancellation_pending;
