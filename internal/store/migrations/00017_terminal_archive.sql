-- +goose Up
ALTER TABLE taxpayer DROP CONSTRAINT IF EXISTS taxpayer_status_check;
ALTER TABLE taxpayer
    ADD CONSTRAINT taxpayer_status_check
    CHECK (status IN ('active', 'dormant', 'suspended', 'deregistered', 'deceased'));

ALTER TABLE taxpayer
    ADD COLUMN IF NOT EXISTS archived_at timestamptz,
    ADD COLUMN IF NOT EXISTS terminal_event_date date,
    ADD COLUMN IF NOT EXISTS closure_reason text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS closure_evidence text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS closure_request text NOT NULL DEFAULT '';

ALTER TABLE taxpayer_status_request
    DROP CONSTRAINT IF EXISTS taxpayer_status_request_previous_state_check;
ALTER TABLE taxpayer_status_request
    ADD CONSTRAINT taxpayer_status_request_previous_state_check
    CHECK (previous_state IN ('active', 'dormant', 'suspended', 'deregistered', 'deceased'));

ALTER TABLE taxpayer_status_request
    DROP CONSTRAINT IF EXISTS taxpayer_status_request_proposed_state_check;
ALTER TABLE taxpayer_status_request
    ADD CONSTRAINT taxpayer_status_request_proposed_state_check
    CHECK (proposed_state IN ('suspended', 'active', 'deregistered', 'deceased'));

ALTER TABLE taxpayer_status_decision
    DROP CONSTRAINT IF EXISTS taxpayer_status_decision_action_check;
ALTER TABLE taxpayer_status_decision
    ADD CONSTRAINT taxpayer_status_decision_action_check
    CHECK (action IN ('status_proposed', 'status_rejected', 'suspended', 'reactivated',
                      'dormant', 'deregistered', 'deceased', 'closure_blocked'));

ALTER TABLE type_registration_status_request
    DROP CONSTRAINT IF EXISTS type_registration_status_request_decision_state_check;
ALTER TABLE type_registration_status_request
    ADD CONSTRAINT type_registration_status_request_decision_state_check
    CHECK (decision_state IN ('pending', 'approved', 'rejected', 'cancelled'));

ALTER TABLE type_registration_decision
    DROP CONSTRAINT IF EXISTS type_registration_decision_action_check;
ALTER TABLE type_registration_decision
    ADD CONSTRAINT type_registration_decision_action_check
    CHECK (action IN ('approved', 'rejected', 'withdrawn', 'activation_blocked',
                      'status_proposed', 'status_rejected', 'suspended', 'reactivated',
                      'closed', 'status_cancelled'));

ALTER TABLE registration_decision
    DROP CONSTRAINT IF EXISTS registration_decision_action_check;
ALTER TABLE registration_decision
    ADD CONSTRAINT registration_decision_action_check
    CHECK (action IN ('submitted', 'held', 'returned', 'rejected', 'approved', 'withdrawn',
                      'revised', 'activated', 'activation_blocked', 'status_proposed',
                      'status_rejected', 'suspended', 'reactivated', 'closed',
                      'status_cancelled'));

-- Once a taxpayer reaches a terminal state its record is immutable and may
-- never be deleted; the TIN remains permanently reserved.
-- +goose StatementBegin
CREATE FUNCTION reject_terminal_taxpayer_mutation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF OLD.status IN ('deregistered', 'deceased') THEN
            RAISE EXCEPTION 'terminal taxpayer is immutable';
        END IF;
        RETURN OLD;
    END IF;
    IF OLD.status IN ('deregistered', 'deceased') THEN
        RAISE EXCEPTION 'terminal taxpayer is immutable';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER taxpayer_terminal_no_mutation
    BEFORE UPDATE OR DELETE ON taxpayer
    FOR EACH ROW
    EXECUTE FUNCTION reject_terminal_taxpayer_mutation();

-- +goose Down
DROP TRIGGER IF EXISTS taxpayer_terminal_no_mutation ON taxpayer;
DROP FUNCTION IF EXISTS reject_terminal_taxpayer_mutation();

ALTER TABLE registration_decision
    DROP CONSTRAINT IF EXISTS registration_decision_action_check;
ALTER TABLE registration_decision
    ADD CONSTRAINT registration_decision_action_check
    CHECK (action IN ('submitted', 'held', 'returned', 'rejected', 'approved', 'withdrawn',
                      'revised', 'activated', 'activation_blocked', 'status_proposed',
                      'status_rejected', 'suspended', 'reactivated', 'closed'));

ALTER TABLE type_registration_decision
    DROP CONSTRAINT IF EXISTS type_registration_decision_action_check;
ALTER TABLE type_registration_decision
    ADD CONSTRAINT type_registration_decision_action_check
    CHECK (action IN ('approved', 'rejected', 'withdrawn', 'activation_blocked',
                      'status_proposed', 'status_rejected', 'suspended', 'reactivated',
                      'closed'));

ALTER TABLE type_registration_status_request
    DROP CONSTRAINT IF EXISTS type_registration_status_request_decision_state_check;
ALTER TABLE type_registration_status_request
    ADD CONSTRAINT type_registration_status_request_decision_state_check
    CHECK (decision_state IN ('pending', 'approved', 'rejected'));

ALTER TABLE taxpayer_status_decision
    DROP CONSTRAINT IF EXISTS taxpayer_status_decision_action_check;
ALTER TABLE taxpayer_status_decision
    ADD CONSTRAINT taxpayer_status_decision_action_check
    CHECK (action IN ('status_proposed', 'status_rejected', 'suspended', 'reactivated', 'dormant'));

ALTER TABLE taxpayer_status_request
    DROP CONSTRAINT IF EXISTS taxpayer_status_request_proposed_state_check;
ALTER TABLE taxpayer_status_request
    ADD CONSTRAINT taxpayer_status_request_proposed_state_check
    CHECK (proposed_state IN ('suspended', 'active'));

ALTER TABLE taxpayer_status_request
    DROP CONSTRAINT IF EXISTS taxpayer_status_request_previous_state_check;
ALTER TABLE taxpayer_status_request
    ADD CONSTRAINT taxpayer_status_request_previous_state_check
    CHECK (previous_state IN ('active', 'dormant', 'suspended'));

ALTER TABLE taxpayer
    DROP COLUMN IF EXISTS closure_request,
    DROP COLUMN IF EXISTS closure_evidence,
    DROP COLUMN IF EXISTS closure_reason,
    DROP COLUMN IF EXISTS terminal_event_date,
    DROP COLUMN IF EXISTS archived_at;
ALTER TABLE taxpayer DROP CONSTRAINT IF EXISTS taxpayer_status_check;
ALTER TABLE taxpayer
    ADD CONSTRAINT taxpayer_status_check
    CHECK (status IN ('active', 'dormant', 'suspended'));
