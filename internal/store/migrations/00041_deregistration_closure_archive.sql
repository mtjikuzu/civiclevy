-- +goose Up
-- Terminal deregistration keeps the archive read-only for a configured
-- retention period and records the effective date and retention metadata in
-- history. Issued credentials are invalidated in the same terminal
-- transaction and remain queryable for audit.
ALTER TABLE taxpayer
    ADD COLUMN IF NOT EXISTS retention_years integer NOT NULL DEFAULT 0 CHECK (retention_years >= 0),
    ADD COLUMN IF NOT EXISTS retention_until date;

ALTER TABLE history_record
    ADD COLUMN IF NOT EXISTS metadata jsonb NOT NULL DEFAULT '{}'::jsonb;

CREATE TABLE issued_credential (
    reference                    text        PRIMARY KEY CHECK (length(reference) > 0),
    taxpayer                     text        NOT NULL REFERENCES taxpayer(reference),
    tax_type                     text        NOT NULL DEFAULT '',
    kind                         text        NOT NULL DEFAULT 'registration',
    serial                       text        NOT NULL DEFAULT '',
    status                       text        NOT NULL CHECK (status IN ('valid', 'invalid')),
    issued_at                    timestamptz NOT NULL,
    invalidated_at               timestamptz,
    invalidation_effective_date  date,
    created_at                   timestamptz NOT NULL,
    updated_at                   timestamptz NOT NULL,
    CONSTRAINT issued_credential_state_check CHECK (
        (status = 'valid' AND invalidated_at IS NULL AND invalidation_effective_date IS NULL)
        OR (status = 'invalid' AND invalidated_at IS NOT NULL AND invalidation_effective_date IS NOT NULL)
    )
);

CREATE INDEX issued_credential_taxpayer_idx
    ON issued_credential (taxpayer, status, reference);

-- A decided terminal status request is part of the read-only terminal archive
-- and may not be rewritten or deleted. Pending requests stay mutable so they
-- can be withdrawn or verified before a decision.
-- +goose StatementBegin
CREATE FUNCTION reject_terminal_status_request_mutation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF OLD.proposed_state IN ('deregistered', 'deceased')
       AND OLD.decision_state <> 'pending' THEN
        RAISE EXCEPTION 'terminal status request is read-only';
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER taxpayer_status_request_terminal_no_mutation
    BEFORE UPDATE OR DELETE ON taxpayer_status_request
    FOR EACH ROW
    EXECUTE FUNCTION reject_terminal_status_request_mutation();

-- +goose Down
DROP TRIGGER IF EXISTS taxpayer_status_request_terminal_no_mutation ON taxpayer_status_request;
DROP FUNCTION IF EXISTS reject_terminal_status_request_mutation();
DROP INDEX IF EXISTS issued_credential_taxpayer_idx;
DROP TABLE IF EXISTS issued_credential;
ALTER TABLE history_record DROP COLUMN IF EXISTS metadata;
ALTER TABLE taxpayer
    DROP COLUMN IF EXISTS retention_until,
    DROP COLUMN IF EXISTS retention_years;
