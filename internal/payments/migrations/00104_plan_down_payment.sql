-- +goose Up
-- An approved plan with a down payment waits for that payment to clear before
-- activation. An unpaid down payment order that expires lapses the plan.
ALTER TABLE payments.plan
    DROP CONSTRAINT plan_state_check,
    DROP CONSTRAINT plan_approved_by_system_check,
    ADD CONSTRAINT plan_state_check CHECK (state IN
        ('draft', 'pending_approval', 'approved', 'awaiting_down_payment', 'activating',
         'active', 'in_grace', 'terminating', 'completed', 'terminated', 'lapsed',
         'rejected', 'withdrawn')),
    ADD CONSTRAINT plan_approved_by_system_check CHECK (
        NOT approved_by_system
        OR (decided_by = '' AND state IN
            ('approved', 'awaiting_down_payment', 'activating', 'active', 'in_grace',
             'terminating', 'completed', 'terminated', 'lapsed'))
    );

-- +goose Down
UPDATE payments.plan SET state = 'approved' WHERE state = 'awaiting_down_payment';
UPDATE payments.plan SET state = 'withdrawn', approved_by_system = false, decided_by = ''
 WHERE state = 'lapsed';

ALTER TABLE payments.plan
    DROP CONSTRAINT plan_approved_by_system_check,
    DROP CONSTRAINT plan_state_check,
    ADD CONSTRAINT plan_state_check CHECK (state IN
        ('draft', 'pending_approval', 'approved', 'activating', 'active', 'in_grace',
         'terminating', 'completed', 'terminated', 'rejected', 'withdrawn')),
    ADD CONSTRAINT plan_approved_by_system_check CHECK (
        NOT approved_by_system
        OR (decided_by = '' AND state IN
            ('approved', 'activating', 'active', 'in_grace', 'terminating', 'completed',
             'terminated'))
    );
