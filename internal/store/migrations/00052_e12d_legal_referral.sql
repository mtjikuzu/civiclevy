-- +goose Up
-- E12d: legal advice referrals and the separate processing clock. Evidence
-- requests are recorded through the existing return history path; this
-- migration adds the legal referral dossier and the pause ledger that records
-- active processing and time on hold separately.
CREATE TABLE legal_referral (
    reference             text        PRIMARY KEY CHECK (length(reference) > 0),
    application           text        NOT NULL REFERENCES party_application(reference),
    application_revision  integer     NOT NULL CHECK (application_revision >= 1),
    question              text        NOT NULL CHECK (length(question) > 0),
    state                 text        NOT NULL CHECK (state IN ('open', 'answered')),
    referred_by           text        NOT NULL CHECK (length(referred_by) > 0),
    office                text        NOT NULL CHECK (length(office) > 0),
    answered_by           text        NOT NULL DEFAULT '',
    opinion               text        NOT NULL DEFAULT '',
    evidence_references   text[]      NOT NULL DEFAULT '{}',
    answered_at           timestamptz,
    pack_version          text        NOT NULL CHECK (length(pack_version) > 0),
    created_at            timestamptz NOT NULL,
    updated_at            timestamptz NOT NULL,
    CONSTRAINT legal_referral_answer_check CHECK (
        (state = 'open' AND answered_by = '' AND opinion = '' AND cardinality(evidence_references) = 0 AND answered_at IS NULL)
        OR
        (state = 'answered' AND length(answered_by) > 0 AND length(opinion) > 0 AND cardinality(evidence_references) > 0 AND answered_at IS NOT NULL)
    )
);

CREATE INDEX legal_referral_application_idx ON legal_referral (application, created_at);
CREATE INDEX legal_referral_open_idx ON legal_referral (office, created_at) WHERE state = 'open';

CREATE UNIQUE INDEX legal_referral_one_open_application
    ON legal_referral (application) WHERE state = 'open';

CREATE TABLE application_processing_clock (
    application       text        PRIMARY KEY REFERENCES party_application(reference),
    state             text        NOT NULL CHECK (state IN ('active', 'paused', 'stopped')),
    active_seconds    bigint      NOT NULL DEFAULT 0 CHECK (active_seconds >= 0),
    on_hold_seconds   bigint      NOT NULL DEFAULT 0 CHECK (on_hold_seconds >= 0),
    hold_reasons      text[]      NOT NULL DEFAULT '{}',
    last_changed_at   timestamptz NOT NULL,
    created_at        timestamptz NOT NULL,
    updated_at        timestamptz NOT NULL,
    CONSTRAINT application_processing_clock_pause_check CHECK (
        (state = 'paused' AND cardinality(hold_reasons) > 0)
        OR (state <> 'paused' AND cardinality(hold_reasons) = 0)
    )
);

-- +goose Down
DROP TABLE application_processing_clock;
DROP INDEX legal_referral_open_idx;
DROP INDEX legal_referral_application_idx;
DROP TABLE legal_referral;