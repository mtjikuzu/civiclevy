-- +goose Up
ALTER TABLE accreditation_exemption
    ADD COLUMN revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    DROP CONSTRAINT accreditation_exemption_state_check,
    DROP CONSTRAINT accreditation_exemption_suspension_check,
    ADD CONSTRAINT accreditation_exemption_state_check
        CHECK (state IN ('active','suspended','expired','revoked','withdrawn')),
    ADD CONSTRAINT accreditation_exemption_suspension_check
        CHECK ((state = 'suspended') = (suspended_at IS NOT NULL));

CREATE TABLE accreditation_status_request (
    reference text PRIMARY KEY,
    accreditation text NOT NULL REFERENCES accreditation_exemption(reference),
    revision integer NOT NULL CHECK (revision > 0),
    proposed_state text NOT NULL CHECK (proposed_state IN ('active','suspended','revoked')),
    effective_date date NOT NULL,
    reason text NOT NULL CHECK (btrim(reason) <> ''),
    maker text NOT NULL CHECK (maker <> ''),
    proposed_at timestamptz NOT NULL,
    approved_by text CHECK (approved_by IS DISTINCT FROM maker),
    approved_at timestamptz,
    CHECK ((approved_at IS NULL) = (approved_by IS NULL))
);

CREATE UNIQUE INDEX accreditation_status_approved
    ON accreditation_status_request (accreditation, revision DESC)
    WHERE approved_by IS NOT NULL;

-- +goose Down
DROP TABLE accreditation_status_request;
ALTER TABLE accreditation_exemption
    DROP COLUMN revision,
    DROP CONSTRAINT accreditation_exemption_state_check,
    DROP CONSTRAINT accreditation_exemption_suspension_check,
    ADD CONSTRAINT accreditation_exemption_state_check CHECK (state IN ('active','suspended')),
    ADD CONSTRAINT accreditation_exemption_suspension_check
        CHECK ((state = 'suspended') = (suspended_at IS NOT NULL));
