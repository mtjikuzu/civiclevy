-- +goose Up
-- Compulsory (proven-liability) registration extends assisted capture with a
-- required statutory source, evidence reference and statutory start date.
-- Independent approval is enforced by constraints and triggers, and the
-- approved start date delivered to Filing is recorded once per registration.
ALTER TABLE party_application
    ADD COLUMN compulsory                     boolean     NOT NULL DEFAULT false,
    ADD COLUMN compulsory_source              text        NOT NULL DEFAULT '',
    ADD COLUMN compulsory_evidence_reference  text        NOT NULL DEFAULT '',
    ADD COLUMN statutory_start                date,
    ADD COLUMN compulsory_approved_by         text        NOT NULL DEFAULT '',
    ADD COLUMN compulsory_approved_at         timestamptz;

ALTER TABLE party_application
    ADD CONSTRAINT party_application_compulsory_fields_check CHECK (
        (compulsory = true AND length(compulsory_source) > 0
            AND length(compulsory_evidence_reference) > 0 AND statutory_start IS NOT NULL)
        OR (compulsory = false AND compulsory_source = ''
            AND compulsory_evidence_reference = '' AND statutory_start IS NULL)
    );
ALTER TABLE party_application
    ADD CONSTRAINT party_application_compulsory_approval_check CHECK (
        (length(compulsory_approved_by) = 0 AND compulsory_approved_at IS NULL)
        OR (length(compulsory_approved_by) > 0 AND compulsory_approved_at IS NOT NULL
            AND compulsory = true)
    );
ALTER TABLE party_application
    ADD CONSTRAINT party_application_compulsory_independent_check CHECK (
        length(compulsory_approved_by) = 0
        OR (compulsory_approved_by <> maker AND compulsory_approved_by <> owner)
    );

-- +goose StatementBegin
CREATE FUNCTION check_compulsory_application_approver() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF length(NEW.compulsory_approved_by) > 0 THEN
        IF NEW.compulsory_approved_by = NEW.maker OR NEW.compulsory_approved_by = NEW.owner
            OR EXISTS (SELECT 1 FROM party_application_contributor c
                       WHERE c.application = NEW.reference
                         AND c.principal = NEW.compulsory_approved_by) THEN
            RAISE EXCEPTION 'compulsory application approval requires an independent approver';
        END IF;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER party_application_compulsory_independent_trigger
    BEFORE UPDATE OF compulsory_approved_by ON party_application
    FOR EACH ROW EXECUTE FUNCTION check_compulsory_application_approver();

ALTER TABLE type_registration
    ADD COLUMN compulsory                    boolean     NOT NULL DEFAULT false,
    ADD COLUMN compulsory_source             text        NOT NULL DEFAULT '',
    ADD COLUMN compulsory_evidence_reference text        NOT NULL DEFAULT '',
    ADD COLUMN statutory_start               date,
    ADD COLUMN approved_by                   text        NOT NULL DEFAULT '',
    ADD COLUMN approved_at                   timestamptz;

ALTER TABLE type_registration
    ADD CONSTRAINT type_registration_compulsory_fields_check CHECK (
        (compulsory = true AND length(compulsory_source) > 0
            AND length(compulsory_evidence_reference) > 0 AND statutory_start IS NOT NULL)
        OR (compulsory = false AND compulsory_source = ''
            AND compulsory_evidence_reference = '' AND statutory_start IS NULL)
    );
ALTER TABLE type_registration
    ADD CONSTRAINT type_registration_compulsory_approval_check CHECK (
        (length(approved_by) = 0 AND approved_at IS NULL)
        OR (length(approved_by) > 0 AND approved_at IS NOT NULL AND compulsory = true)
    );
ALTER TABLE type_registration
    ADD CONSTRAINT type_registration_compulsory_independent_check CHECK (
        length(approved_by) = 0 OR approved_by <> requester
    );

-- +goose StatementBegin
CREATE FUNCTION check_compulsory_type_approver() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF length(NEW.approved_by) > 0 THEN
        IF NEW.approved_by = NEW.requester
            OR EXISTS (SELECT 1 FROM type_registration_contributor c
                       WHERE c.registration = NEW.reference
                         AND c.principal = NEW.approved_by) THEN
            RAISE EXCEPTION 'compulsory type approval requires an independent approver';
        END IF;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER type_registration_compulsory_independent_trigger
    BEFORE UPDATE OF approved_by ON type_registration
    FOR EACH ROW EXECUTE FUNCTION check_compulsory_type_approver();

-- Local Filing projection for approved compulsory starts. The registration
-- unique key makes delivery replay idempotent per approved registration.
CREATE TABLE filing_registration_start (
    reference      text        PRIMARY KEY CHECK (length(reference) > 0),
    event_id       text        NOT NULL UNIQUE REFERENCES domain_events_outbox(event_id),
    application    text        NOT NULL DEFAULT '',
    registration   text        NOT NULL CHECK (length(registration) > 0),
    taxpayer       text        NOT NULL CHECK (length(taxpayer) > 0),
    tax_type       text        NOT NULL CHECK (length(tax_type) > 0),
    effective_date date        NOT NULL,
    payload        jsonb       NOT NULL,
    applied_at     timestamptz NOT NULL,
    CONSTRAINT filing_registration_start_payload_object
        CHECK (jsonb_typeof(payload) = 'object'),
    CONSTRAINT filing_registration_start_registration_key UNIQUE (registration)
);
CREATE INDEX filing_registration_start_taxpayer_idx
    ON filing_registration_start (taxpayer, effective_date, registration);

-- +goose Down
DROP INDEX IF EXISTS filing_registration_start_taxpayer_idx;
DROP TABLE IF EXISTS filing_registration_start;
DROP TRIGGER IF EXISTS type_registration_compulsory_independent_trigger ON type_registration;
DROP FUNCTION IF EXISTS check_compulsory_type_approver();
ALTER TABLE type_registration
    DROP CONSTRAINT type_registration_compulsory_independent_check,
    DROP CONSTRAINT type_registration_compulsory_approval_check,
    DROP CONSTRAINT type_registration_compulsory_fields_check,
    DROP COLUMN approved_at,
    DROP COLUMN approved_by,
    DROP COLUMN statutory_start,
    DROP COLUMN compulsory_evidence_reference,
    DROP COLUMN compulsory_source,
    DROP COLUMN compulsory;
DROP TRIGGER IF EXISTS party_application_compulsory_independent_trigger ON party_application;
DROP FUNCTION IF EXISTS check_compulsory_application_approver();
ALTER TABLE party_application
    DROP CONSTRAINT party_application_compulsory_independent_check,
    DROP CONSTRAINT party_application_compulsory_approval_check,
    DROP CONSTRAINT party_application_compulsory_fields_check,
    DROP COLUMN compulsory_approved_at,
    DROP COLUMN compulsory_approved_by,
    DROP COLUMN statutory_start,
    DROP COLUMN compulsory_evidence_reference,
    DROP COLUMN compulsory_source,
    DROP COLUMN compulsory;