-- +goose Up
-- Terminal ground verification now trusts a local confirmation adapter or
-- specific verified documentary evidence attached to the case. Evidence rows
-- record the issuer, issue date and verified state, while linked parties keep
-- officials returned by an authoritative confirmation idempotently.
CREATE DOMAIN terminal_ground_code AS text
    CHECK (VALUE IN (
        '', 'death', 'liquidation', 'closure', 'dissolution',
        'permanent_emigration', 'liquidated'
    ));

ALTER TABLE deregistration_ground_verification
    DROP CONSTRAINT IF EXISTS deregistration_ground_verification_ground_check;
ALTER TABLE deregistration_ground_verification
    ALTER COLUMN ground TYPE terminal_ground_code USING ground::terminal_ground_code;
ALTER TABLE deregistration_ground_verification
    ADD CONSTRAINT deregistration_ground_verification_ground_check
    CHECK (ground ~ '^(death|liquidation|closure|dissolution|permanent_emigration)$');

ALTER TABLE deregistration_ground_verification
    ADD COLUMN IF NOT EXISTS adapter_status text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS confirmation_issuer text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS confirmation_reference text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS confirmation_date date,
    ADD COLUMN IF NOT EXISTS terminal_outcome terminal_ground_code NOT NULL DEFAULT ''
        CHECK (terminal_outcome ~ '^(closure|death|liquidated)?$');

ALTER TABLE taxpayer_status_request
    ADD COLUMN IF NOT EXISTS terminal_outcome terminal_ground_code NOT NULL DEFAULT ''
        CHECK (terminal_outcome ~ '^(closure|death|liquidated)?$');
UPDATE taxpayer_status_request
SET terminal_outcome = CASE proposed_state
        WHEN 'deceased' THEN 'death'
        WHEN 'deregistered' THEN 'closure'
        ELSE ''
    END
WHERE length(terminal_outcome) = 0;

CREATE TABLE terminal_ground_evidence (
    case_reference text        NOT NULL REFERENCES taxpayer_status_request(reference) ON DELETE CASCADE,
    taxpayer       text        NOT NULL REFERENCES taxpayer(reference),
    ground         terminal_ground_code NOT NULL,
    kind           text        NOT NULL CHECK (length(kind) > 0),
    reference      text        NOT NULL CHECK (length(reference) > 0),
    issuer         text        NOT NULL DEFAULT '',
    issue_date     date,
    state          text        NOT NULL,
    verified       boolean     NOT NULL DEFAULT false,
    verified_by    text        NOT NULL DEFAULT '',
    verified_at    timestamptz,
    attached_at    timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL,
    PRIMARY KEY (case_reference, ground, kind, reference),
    CONSTRAINT terminal_ground_evidence_state_check CHECK (
        (state = 'verified' AND verified)
        OR (state = 'attached' AND NOT verified)
    )
);

CREATE INDEX terminal_ground_evidence_case_idx
    ON terminal_ground_evidence (case_reference, ground, kind);

CREATE TABLE case_linked_party (
    case_reference       text        NOT NULL REFERENCES taxpayer_status_request(reference) ON DELETE CASCADE,
    role                 text        NOT NULL CHECK (role IN ('executor', 'liquidator', 'officer')),
    identifier           text        NOT NULL CHECK (length(identifier) > 0),
    name                 text        NOT NULL CHECK (length(name) > 0),
    contact              text        NOT NULL DEFAULT '',
    address              text        NOT NULL DEFAULT '',
    capacity             text        NOT NULL DEFAULT '',
    source               text        NOT NULL CHECK (source IN ('adapter_confirmation')),
    confirmation_reference text      NOT NULL DEFAULT '',
    created_at           timestamptz NOT NULL,
    updated_at           timestamptz NOT NULL,
    PRIMARY KEY (case_reference, role, identifier)
);

CREATE INDEX case_linked_party_case_idx
    ON case_linked_party (case_reference, role);

-- +goose Down
DROP INDEX IF EXISTS case_linked_party_case_idx;
DROP TABLE IF EXISTS case_linked_party;
DROP INDEX IF EXISTS terminal_ground_evidence_case_idx;
DROP TABLE IF EXISTS terminal_ground_evidence;
ALTER TABLE taxpayer_status_request DROP COLUMN IF EXISTS terminal_outcome;
ALTER TABLE deregistration_ground_verification
    DROP COLUMN IF EXISTS terminal_outcome,
    DROP COLUMN IF EXISTS confirmation_date,
    DROP COLUMN IF EXISTS confirmation_reference,
    DROP COLUMN IF EXISTS confirmation_issuer,
    DROP COLUMN IF EXISTS adapter_status;
ALTER TABLE deregistration_ground_verification
    DROP CONSTRAINT IF EXISTS deregistration_ground_verification_ground_check;
ALTER TABLE deregistration_ground_verification
    ALTER COLUMN ground TYPE text USING ground::text;
DROP DOMAIN IF EXISTS terminal_ground_code;
ALTER TABLE deregistration_ground_verification
    ADD CONSTRAINT deregistration_ground_verification_ground_check
    CHECK (ground ~ '^(death|liquidation|closure)$');
