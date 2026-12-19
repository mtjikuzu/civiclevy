-- +goose Up
-- Officer-facing suspension expiry review records: each evidenced extension
-- stores the requested reason and end date it was granted for, and each
-- officer referral for reactivation or closure records its outcome, reason and
-- actor for audit and queue views.
CREATE TABLE suspension_extension (
    id                   bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    reference            text        NOT NULL UNIQUE CHECK (length(reference) > 0),
    case_ref             text        NOT NULL REFERENCES suspension_case(reference) ON DELETE CASCADE,
    previous_end_date    date,
    end_date             date        NOT NULL,
    reason               text        NOT NULL CHECK (length(reason) > 0),
    evidence_references  text[]      NOT NULL DEFAULT '{}'::text[],
    recorded_by          text        NOT NULL CHECK (length(recorded_by) > 0),
    recorded_at          timestamptz NOT NULL
);

CREATE INDEX suspension_extension_case_idx
    ON suspension_extension (case_ref, id);

CREATE TABLE suspension_referral (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    reference    text        NOT NULL UNIQUE CHECK (length(reference) > 0),
    case_ref     text        NOT NULL REFERENCES suspension_case(reference) ON DELETE CASCADE,
    target       text        NOT NULL CHECK (target IN ('reactivation', 'closure')),
    reason       text        NOT NULL CHECK (length(reason) > 0),
    recorded_by  text        NOT NULL CHECK (length(recorded_by) > 0),
    recorded_at  timestamptz NOT NULL
);

CREATE INDEX suspension_referral_case_idx
    ON suspension_referral (case_ref, id);

-- +goose Down
DROP INDEX IF EXISTS suspension_referral_case_idx;
DROP TABLE IF EXISTS suspension_referral;
DROP INDEX IF EXISTS suspension_extension_case_idx;
DROP TABLE IF EXISTS suspension_extension;
