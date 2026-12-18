-- +goose Up
-- A pending terminal taxpayer status request may be withdrawn by its maker or
-- the owner; cancelled is the existing status-request withdrawal decision.
ALTER TABLE taxpayer_status_request
    DROP CONSTRAINT IF EXISTS taxpayer_status_request_decision_state_check;
ALTER TABLE taxpayer_status_request
    ADD CONSTRAINT taxpayer_status_request_decision_state_check
    CHECK (decision_state IN ('pending', 'approved', 'rejected', 'cancelled'));

ALTER TABLE taxpayer_status_decision
    DROP CONSTRAINT IF EXISTS taxpayer_status_decision_action_check;
ALTER TABLE taxpayer_status_decision
    ADD CONSTRAINT taxpayer_status_decision_action_check
    CHECK (action IN ('status_proposed', 'status_rejected', 'suspended', 'reactivated',
                      'dormant', 'deregistered', 'deceased', 'closure_blocked',
                      'status_cancelled'));

-- Final-period truncation and restoration instructions queued to Filing for a
-- deregistration case. The deterministic reference and the (case_ref,
-- instruction) unique key make commit and withdrawal replays idempotent.
CREATE TABLE deregistration_filing_instruction (
    reference   text        PRIMARY KEY CHECK (length(reference) > 0),
    case_ref    text        NOT NULL REFERENCES taxpayer_status_request(reference) ON DELETE CASCADE,
    taxpayer    text        NOT NULL REFERENCES taxpayer(reference),
    instruction text        NOT NULL CHECK (instruction IN ('truncate', 'restore')),
    payload     jsonb       NOT NULL,
    created_at  timestamptz NOT NULL,
    CONSTRAINT deregistration_filing_instruction_case_instruction_key
        UNIQUE (case_ref, instruction),
    CONSTRAINT deregistration_filing_instruction_payload_object
        CHECK (jsonb_typeof(payload) = 'object')
);

CREATE INDEX deregistration_filing_instruction_case_idx
    ON deregistration_filing_instruction (case_ref, created_at, reference);

-- Extend the existing target lock so a pending terminal deregistration case
-- locks its active scheduled tax type (monthly VAT). Suspension locking and
-- the CV001 violation code are unchanged, and the same lock guard releases the
-- target as soon as the case is rejected, cancelled or committed.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION enforce_suspension_type_lock() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    pending_ref text;
BEGIN
    SELECT reference INTO pending_ref
    FROM suspension_case
    WHERE state IN ('opened', 'checks_recorded', 'blocked', 'cleared')
      AND (registration = OLD.reference OR tax_type = OLD.type)
    LIMIT 1;
    IF pending_ref IS NOT NULL THEN
        RAISE EXCEPTION 'suspension_lock: tax type % is locked by suspension case %', OLD.type, pending_ref
            USING ERRCODE = 'CV001';
    END IF;
    IF OLD.frequency IS NOT NULL AND length(OLD.frequency) > 0
       AND OLD.state IN ('active', 'suspended') THEN
        SELECT c.reference INTO pending_ref
        FROM taxpayer_status_request c
        WHERE c.taxpayer = OLD.taxpayer
          AND c.decision_state = 'pending'
          AND c.proposed_state IN ('deregistered', 'deceased')
        ORDER BY c.created_at, c.reference
        LIMIT 1;
        IF pending_ref IS NOT NULL THEN
            RAISE EXCEPTION 'suspension_lock: tax type % is locked by deregistration case %', OLD.type, pending_ref
                USING ERRCODE = 'CV001';
        END IF;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose Down
DROP INDEX IF EXISTS deregistration_filing_instruction_case_idx;
DROP TABLE IF EXISTS deregistration_filing_instruction;
ALTER TABLE taxpayer_status_decision
    DROP CONSTRAINT IF EXISTS taxpayer_status_decision_action_check;
ALTER TABLE taxpayer_status_decision
    ADD CONSTRAINT taxpayer_status_decision_action_check
    CHECK (action IN ('status_proposed', 'status_rejected', 'suspended', 'reactivated',
                      'dormant', 'deregistered', 'deceased', 'closure_blocked'));
ALTER TABLE taxpayer_status_request
    DROP CONSTRAINT IF EXISTS taxpayer_status_request_decision_state_check;
ALTER TABLE taxpayer_status_request
    ADD CONSTRAINT taxpayer_status_request_decision_state_check
    CHECK (decision_state IN ('pending', 'approved', 'rejected'));

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION enforce_suspension_type_lock() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    pending_ref text;
BEGIN
    SELECT reference INTO pending_ref
    FROM suspension_case
    WHERE state IN ('opened', 'checks_recorded', 'blocked', 'cleared')
      AND (registration = OLD.reference OR tax_type = OLD.type)
    LIMIT 1;
    IF pending_ref IS NOT NULL THEN
        RAISE EXCEPTION 'suspension_lock: tax type % is locked by suspension case %', OLD.type, pending_ref
            USING ERRCODE = 'CV001';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
