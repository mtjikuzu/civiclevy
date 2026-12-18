-- +goose Up
-- Deregistration and death grounds are verified against a local register
-- check or mandatory documentary evidence. The case row keeps the current
-- verification state and missing-proof checklist so a blocked case survives a
-- reload; each case has at most one retained verification record.
ALTER TABLE taxpayer_status_request
    ADD COLUMN IF NOT EXISTS verification_state text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS missing_proofs text[] NOT NULL DEFAULT '{}'::text[];

ALTER TABLE taxpayer_status_request
    ADD CONSTRAINT taxpayer_status_request_verification_state_check
    CHECK (verification_state IN (
        '', 'pending', 'confirmed', 'rejected', 'blocked_missing_proof'
    ));

CREATE TABLE deregistration_ground_verification (
    reference          text        PRIMARY KEY CHECK (length(reference) > 0),
    case_reference     text        NOT NULL UNIQUE REFERENCES taxpayer_status_request(reference) ON DELETE CASCADE,
    taxpayer           text        NOT NULL REFERENCES taxpayer(reference),
    tin                text        NOT NULL CHECK (length(tin) > 0),
    ground             text        NOT NULL CHECK (ground IN ('death', 'liquidation', 'closure')),
    source             text        NOT NULL CHECK (source IN ('local_register_check', 'documentary_evidence')),
    outcome            text        NOT NULL CHECK (outcome IN (
                           'confirmed', 'pending', 'rejected', 'blocked_missing_proof'
                       )),
    evidence_items     text[]      NOT NULL DEFAULT '{}'::text[],
    evidence_references text[]     NOT NULL DEFAULT '{}'::text[],
    missing_proofs     text[]      NOT NULL DEFAULT '{}'::text[],
    register_reference text        NOT NULL DEFAULT '',
    register_confirmed boolean,
    event_date         date,
    executor_reference text        NOT NULL DEFAULT '',
    reason             text        NOT NULL DEFAULT '',
    verified_by        text        NOT NULL CHECK (length(verified_by) > 0),
    created_at         timestamptz NOT NULL,
    updated_at         timestamptz NOT NULL
);

CREATE INDEX deregistration_ground_verification_taxpayer_idx
    ON deregistration_ground_verification (taxpayer, created_at, reference);

CREATE INDEX deregistration_ground_verification_tin_idx
    ON deregistration_ground_verification (tin, created_at, reference);

-- +goose Down
DROP INDEX IF EXISTS deregistration_ground_verification_tin_idx;
DROP INDEX IF EXISTS deregistration_ground_verification_taxpayer_idx;
DROP TABLE IF EXISTS deregistration_ground_verification;
ALTER TABLE taxpayer_status_request
    DROP CONSTRAINT IF EXISTS taxpayer_status_request_verification_state_check,
    DROP COLUMN IF EXISTS missing_proofs,
    DROP COLUMN IF EXISTS verification_state;
