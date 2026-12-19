-- +goose Up
-- Single tax type closure records the date the final clearance gate passed,
-- archives only that account read-only for the configured retention period
-- and preserves its append-only history.
ALTER TABLE deregistration_clearance
    ADD COLUMN IF NOT EXISTS cleared_at timestamptz;

ALTER TABLE type_registration
    ADD COLUMN IF NOT EXISTS archived_at timestamptz,
    ADD COLUMN IF NOT EXISTS terminal_event_date date,
    ADD COLUMN IF NOT EXISTS closure_reason text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS closure_evidence text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS closure_request text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS retention_years integer NOT NULL DEFAULT 0 CHECK (retention_years >= 0),
    ADD COLUMN IF NOT EXISTS retention_until date;

CREATE INDEX type_registration_archived_idx
    ON type_registration (taxpayer, archived_at)
    WHERE archived_at IS NOT NULL;

-- An archived account is part of the read-only retention archive and may not
-- be rewritten or deleted. Sibling accounts stay mutable.
-- +goose StatementBegin
CREATE FUNCTION reject_archived_type_registration_mutation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF OLD.archived_at IS NOT NULL THEN
        RAISE EXCEPTION 'archived type registration is read-only';
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER type_registration_archived_no_mutation
    BEFORE UPDATE OR DELETE ON type_registration
    FOR EACH ROW
    EXECUTE FUNCTION reject_archived_type_registration_mutation();

-- A decided closure request is part of the read-only account archive. Pending
-- requests stay mutable so they can be verified, withdrawn or decided.
-- +goose StatementBegin
CREATE FUNCTION reject_closed_type_status_request_mutation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF OLD.proposed_state = 'closed' AND OLD.decision_state <> 'pending' THEN
        RAISE EXCEPTION 'closed type status request is read-only';
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER type_registration_status_request_closed_no_mutation
    BEFORE UPDATE OR DELETE ON type_registration_status_request
    FOR EACH ROW
    EXECUTE FUNCTION reject_closed_type_status_request_mutation();

-- +goose Down
DROP TRIGGER IF EXISTS type_registration_status_request_closed_no_mutation ON type_registration_status_request;
DROP FUNCTION IF EXISTS reject_closed_type_status_request_mutation();
DROP TRIGGER IF EXISTS type_registration_archived_no_mutation ON type_registration;
DROP FUNCTION IF EXISTS reject_archived_type_registration_mutation();
DROP INDEX IF EXISTS type_registration_archived_idx;
ALTER TABLE type_registration
    DROP COLUMN IF EXISTS retention_until,
    DROP COLUMN IF EXISTS retention_years,
    DROP COLUMN IF EXISTS closure_request,
    DROP COLUMN IF EXISTS closure_evidence,
    DROP COLUMN IF EXISTS closure_reason,
    DROP COLUMN IF EXISTS terminal_event_date,
    DROP COLUMN IF EXISTS archived_at;
ALTER TABLE deregistration_clearance
    DROP COLUMN IF EXISTS cleared_at;
