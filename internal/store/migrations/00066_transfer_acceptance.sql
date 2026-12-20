-- +goose Up
-- Receiving-office acceptance activates the destination office and segment,
-- releases the taxpayer reservation and closes the acceptance task.
ALTER TABLE party ADD COLUMN service_group text NOT NULL DEFAULT '';
ALTER TABLE transfer_case
    ADD COLUMN accepted_by text NOT NULL DEFAULT '',
    ADD COLUMN accepted_at timestamptz;
ALTER TABLE transfer_case DROP CONSTRAINT IF EXISTS transfer_case_handover_check;
ALTER TABLE transfer_case
    ADD CONSTRAINT transfer_case_acceptance_state_check CHECK (
        state IN ('pending', 'transferred', 'accepted')
        AND (
            (state = 'pending' AND length(approved_by) = 0 AND approved_at IS NULL)
            OR (state IN ('transferred', 'accepted') AND length(approved_by) > 0 AND approved_at IS NOT NULL)
        )
    );
ALTER TABLE transfer_case
    ADD CONSTRAINT transfer_case_accepted_check CHECK (
        (state = 'accepted' AND length(accepted_by) > 0 AND accepted_at IS NOT NULL)
        OR (state <> 'accepted' AND length(accepted_by) = 0 AND accepted_at IS NULL)
    );
ALTER TABLE transfer_acceptance_task DROP CONSTRAINT IF EXISTS transfer_acceptance_task_state_check;
ALTER TABLE transfer_acceptance_task
    ADD CONSTRAINT transfer_acceptance_task_state_check CHECK (state IN ('pending', 'accepted'));

-- +goose Down
ALTER TABLE transfer_acceptance_task DROP CONSTRAINT IF EXISTS transfer_acceptance_task_state_check;
ALTER TABLE transfer_acceptance_task
    ADD CONSTRAINT transfer_acceptance_task_state_check CHECK (state = 'pending');
ALTER TABLE transfer_case DROP CONSTRAINT IF EXISTS transfer_case_accepted_check;
ALTER TABLE transfer_case DROP CONSTRAINT IF EXISTS transfer_case_acceptance_state_check;
ALTER TABLE transfer_case
    ADD CONSTRAINT transfer_case_handover_check CHECK (
        (state = 'pending' AND length(approved_by) = 0 AND approved_at IS NULL)
        OR (state = 'transferred' AND length(approved_by) > 0 AND approved_at IS NOT NULL)
    );
ALTER TABLE transfer_case
    DROP COLUMN accepted_at,
    DROP COLUMN accepted_by;
ALTER TABLE party DROP COLUMN service_group;
