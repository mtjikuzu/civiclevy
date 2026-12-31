-- +goose Up
-- Failed, recalled and unclaimed payout instructions and the returned claim
-- that follows keep their outcome on the row. A returned claim remains closed
-- with its voucher and residual.
ALTER TABLE payments.payout_instruction
    DROP CONSTRAINT payout_instruction_state_check,
    ADD CONSTRAINT payout_instruction_state_check
        CHECK (state IN ('queued', 'withdrawn', 'sent', 'settled',
                         'failed', 'recalled', 'unclaimed'));

ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_state_check,
    DROP CONSTRAINT refund_claim_approved_by_system_check,
    DROP CONSTRAINT refund_claim_settlement_check,
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN
        ('submitted', 'verifying', 'reserved', 'refused', 'pending_approval', 'reducing', 'approved',
         'withdrawn', 'rejected', 'settled_by_set_off', 'awaiting_funding', 'offsetting', 'queued', 'paid', 'returned')
        OR (state = 'carried_forward' AND intake = 'assessment')),
    ADD CONSTRAINT refund_claim_approved_by_system_check CHECK (
        NOT approved_by_system OR state IN ('approved', 'settled_by_set_off', 'awaiting_funding', 'offsetting', 'queued', 'paid', 'returned')),
    ADD CONSTRAINT refund_claim_settlement_check CHECK (
        (voucher_number IS NOT NULL) = (net_residual_minor IS NOT NULL)
        AND (state IN ('settled_by_set_off', 'awaiting_funding', 'offsetting', 'queued', 'paid', 'returned')) = (net_residual_minor IS NOT NULL)
        AND (state = 'settled_by_set_off') = (net_residual_minor IS NOT DISTINCT FROM 0));

-- +goose Down
UPDATE payments.refund_claim SET state = 'paid' WHERE state = 'returned';
ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_settlement_check,
    DROP CONSTRAINT refund_claim_approved_by_system_check,
    DROP CONSTRAINT refund_claim_state_check,
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN
        ('submitted', 'verifying', 'reserved', 'refused', 'pending_approval', 'reducing', 'approved',
         'withdrawn', 'rejected', 'settled_by_set_off', 'awaiting_funding', 'offsetting', 'queued', 'paid')
        OR (state = 'carried_forward' AND intake = 'assessment')),
    ADD CONSTRAINT refund_claim_approved_by_system_check CHECK (
        NOT approved_by_system OR state IN ('approved', 'settled_by_set_off', 'awaiting_funding', 'offsetting', 'queued', 'paid')),
    ADD CONSTRAINT refund_claim_settlement_check CHECK (
        (voucher_number IS NOT NULL) = (net_residual_minor IS NOT NULL)
        AND (state IN ('settled_by_set_off', 'awaiting_funding', 'offsetting', 'queued', 'paid')) = (net_residual_minor IS NOT NULL)
        AND (state = 'settled_by_set_off') = (net_residual_minor IS NOT DISTINCT FROM 0));

UPDATE payments.payout_instruction SET state = 'settled' WHERE state IN ('recalled', 'unclaimed');
UPDATE payments.payout_instruction SET state = 'sent' WHERE state = 'failed';
ALTER TABLE payments.payout_instruction
    DROP CONSTRAINT payout_instruction_state_check,
    ADD CONSTRAINT payout_instruction_state_check
        CHECK (state IN ('queued', 'withdrawn', 'sent', 'settled'));
