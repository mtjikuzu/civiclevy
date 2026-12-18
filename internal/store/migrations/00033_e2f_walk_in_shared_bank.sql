-- +goose Up
-- Walk-in representative authority captured with each profile-amendment
-- submission revision. Evidence references are validated against the pack
-- token format before persistence.
CREATE TABLE walk_in_authority (
    reference                        text        PRIMARY KEY CHECK (length(reference) > 0),
    application                      text        NOT NULL REFERENCES party_application(reference),
    application_revision             integer     NOT NULL CHECK (application_revision >= 1),
    representative                   text        NOT NULL CHECK (length(representative) > 0),
    identity_evidence_references     text[]      NOT NULL CHECK (cardinality(identity_evidence_references) >= 2),
    power_of_attorney_references     text[]      NOT NULL CHECK (cardinality(power_of_attorney_references) >= 1),
    digital_bank_authority           boolean     NOT NULL DEFAULT false,
    digital_bank_authority_reference text        NOT NULL DEFAULT '',
    created_at                       timestamptz NOT NULL,
    CONSTRAINT walk_in_authority_proposal_key UNIQUE (application, application_revision),
    CONSTRAINT walk_in_authority_digital_check CHECK (
        (digital_bank_authority = false AND digital_bank_authority_reference = '')
        OR (digital_bank_authority = true AND length(digital_bank_authority_reference) > 0)
    )
);

CREATE INDEX walk_in_authority_application_idx
    ON walk_in_authority (application, application_revision);

-- One shared-bank evaluation per proposal revision. The stored bank reference
-- is the proposing taxpayer's own value; no other TIN or holder is recorded.
CREATE TABLE shared_bank_request (
    reference              text        PRIMARY KEY CHECK (length(reference) > 0),
    application            text        NOT NULL REFERENCES party_application(reference),
    application_revision   integer     NOT NULL CHECK (application_revision >= 1),
    party                  text        NOT NULL REFERENCES party(reference),
    taxpayer               text        NOT NULL DEFAULT '',
    bank_reference         text        NOT NULL CHECK (length(bank_reference) > 0),
    shared                 boolean     NOT NULL DEFAULT true CHECK (shared),
    cleared                boolean     NOT NULL DEFAULT false,
    confirmation_reference text        NOT NULL DEFAULT '',
    created_at             timestamptz NOT NULL,
    updated_at             timestamptz NOT NULL,
    CONSTRAINT shared_bank_request_proposal_key UNIQUE (application, application_revision),
    CONSTRAINT shared_bank_request_confirmation_check CHECK (
        (cleared = false AND confirmation_reference = '')
        OR (cleared = true AND length(confirmation_reference) > 0)
    )
);

CREATE INDEX shared_bank_request_party_idx
    ON shared_bank_request (party, application_revision DESC);

-- Risk-signal queue entry emitted once for each shared-bank proposal revision.
CREATE TABLE risk_signal (
    reference            text        PRIMARY KEY CHECK (length(reference) > 0),
    application          text        NOT NULL REFERENCES party_application(reference),
    application_revision integer     NOT NULL CHECK (application_revision >= 1),
    party                text        NOT NULL DEFAULT '',
    taxpayer             text        NOT NULL DEFAULT '',
    signal_type          text        NOT NULL CHECK (signal_type IN ('shared_bank_reference')),
    severity             text        NOT NULL CHECK (severity IN ('elevated')),
    bank_reference       text        NOT NULL DEFAULT '',
    state                text        NOT NULL CHECK (state IN ('queued', 'cleared')),
    created_at           timestamptz NOT NULL,
    updated_at           timestamptz NOT NULL,
    CONSTRAINT risk_signal_proposal_key UNIQUE (application, application_revision, signal_type)
);

CREATE INDEX risk_signal_queue_idx
    ON risk_signal (state, created_at, reference);

-- +goose Down
DROP INDEX IF EXISTS risk_signal_queue_idx;
DROP TABLE risk_signal;
DROP INDEX IF EXISTS shared_bank_request_party_idx;
DROP TABLE shared_bank_request;
DROP INDEX IF EXISTS walk_in_authority_application_idx;
DROP TABLE walk_in_authority;
