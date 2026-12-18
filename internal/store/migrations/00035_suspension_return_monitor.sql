-- +goose Up
-- Suspension requests monitor prerequisite returns due through the proposed
-- suspension date. The request stores the itemized periods shown to the owner,
-- the acknowledgement/timer instants and the idempotent monitor state.
ALTER TABLE type_registration_status_request
    ADD COLUMN IF NOT EXISTS outstanding_returns jsonb NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN IF NOT EXISTS acknowledged_at timestamptz,
    ADD COLUMN IF NOT EXISTS reminder_due_on date,
    ADD COLUMN IF NOT EXISTS cancel_due_on date,
    ADD COLUMN IF NOT EXISTS reminder_sent_at timestamptz,
    ADD COLUMN IF NOT EXISTS cancellation_sent_at timestamptz,
    ADD COLUMN IF NOT EXISTS monitor_state text NOT NULL DEFAULT 'none',
    ADD COLUMN IF NOT EXISTS monitor_closed_at timestamptz;

ALTER TABLE type_registration_status_request
    ADD CONSTRAINT type_registration_status_outstanding_returns_check
        CHECK (jsonb_typeof(outstanding_returns) = 'array'),
    ADD CONSTRAINT type_registration_status_monitor_state_check
        CHECK (monitor_state IN ('none', 'monitoring', 'reminded', 'satisfied', 'cancelled'));

CREATE INDEX type_registration_status_monitor_due_idx
    ON type_registration_status_request (cancel_due_on, reminder_due_on, reference)
    WHERE decision_state = 'pending' AND proposed_state = 'suspended'
      AND monitor_closed_at IS NULL;

-- +goose Down
DROP INDEX IF EXISTS type_registration_status_monitor_due_idx;
ALTER TABLE type_registration_status_request
    DROP CONSTRAINT IF EXISTS type_registration_status_monitor_state_check,
    DROP CONSTRAINT IF EXISTS type_registration_status_outstanding_returns_check,
    DROP COLUMN IF EXISTS monitor_closed_at,
    DROP COLUMN IF EXISTS monitor_state,
    DROP COLUMN IF EXISTS cancellation_sent_at,
    DROP COLUMN IF EXISTS reminder_sent_at,
    DROP COLUMN IF EXISTS cancel_due_on,
    DROP COLUMN IF EXISTS reminder_due_on,
    DROP COLUMN IF EXISTS acknowledged_at,
    DROP COLUMN IF EXISTS outstanding_returns;
