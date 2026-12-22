-- +goose Up
-- Rejection preserves the approval snapshot when it follows handover.
ALTER TABLE transfer_case
    DROP CONSTRAINT transfer_case_acceptance_state_check,
    ADD CONSTRAINT transfer_case_acceptance_state_check CHECK (
        (state IN ('pending', 'withdrawn', 'rejected') AND approved_by = '' AND approved_at IS NULL)
        OR (state IN ('transferred', 'accepted', 'rejected') AND approved_by <> '' AND approved_at IS NOT NULL)
    );
ALTER TABLE transfer_acceptance_task
    DROP CONSTRAINT transfer_acceptance_task_state_check,
    ADD CONSTRAINT transfer_acceptance_task_state_check CHECK (state IN ('pending', 'accepted', 'rejected'));

-- +goose Down
-- Refuse downgrade if it would require reopening closed transfers.
ALTER TABLE transfer_acceptance_task
    DROP CONSTRAINT transfer_acceptance_task_state_check,
    ADD CONSTRAINT transfer_acceptance_task_state_check CHECK (state IN ('pending', 'accepted'));
ALTER TABLE transfer_case
    DROP CONSTRAINT transfer_case_acceptance_state_check,
    ADD CONSTRAINT transfer_case_acceptance_state_check CHECK (
        (state = 'pending' AND approved_by = '' AND approved_at IS NULL)
        OR (state IN ('transferred', 'accepted') AND approved_by <> '' AND approved_at IS NOT NULL)
    );
