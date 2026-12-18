-- +goose Up
-- Reason-coded suspension expiry: each time-bound suspension carries its reason,
-- start and end dates, extension evidence and a durable review flag. A
-- uniqueness key on suspension, warning kind and window makes daily warnings
-- and case-officer review tasks idempotent across repeated runs.
ALTER TABLE suspension_case
    ADD COLUMN IF NOT EXISTS reason_code text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS start_date date,
    ADD COLUMN IF NOT EXISTS end_date date,
    ADD COLUMN IF NOT EXISTS evidence_references text[] NOT NULL DEFAULT '{}'::text[],
    ADD COLUMN IF NOT EXISTS review_flagged boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS review_flagged_at timestamptz;

ALTER TABLE suspension_case
    ADD CONSTRAINT suspension_case_end_date_check
        CHECK (end_date IS NULL OR start_date IS NULL OR end_date >= start_date),
    ADD CONSTRAINT suspension_case_review_flag_check
        CHECK ((review_flagged = false AND review_flagged_at IS NULL)
            OR (review_flagged = true AND review_flagged_at IS NOT NULL));

CREATE TABLE suspension_expiry_notice (
    id                   bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    suspension_reference text        NOT NULL REFERENCES suspension_case(reference) ON DELETE CASCADE,
    kind                 text        NOT NULL CHECK (kind IN ('owner_warning', 'case_officer_review')),
    window_key           text        NOT NULL CHECK (length(window_key) > 0),
    recorded_at          timestamptz NOT NULL,
    CONSTRAINT suspension_expiry_notice_key UNIQUE (suspension_reference, kind, window_key)
);

CREATE INDEX suspension_expiry_notice_case_idx
    ON suspension_expiry_notice (suspension_reference, id);

CREATE INDEX suspension_case_expiry_due_idx
    ON suspension_case (end_date, reference)
    WHERE state = 'executed' AND end_date IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS suspension_case_expiry_due_idx;
DROP INDEX IF EXISTS suspension_expiry_notice_case_idx;
DROP TABLE IF EXISTS suspension_expiry_notice;
ALTER TABLE suspension_case
    DROP CONSTRAINT IF EXISTS suspension_case_review_flag_check,
    DROP CONSTRAINT IF EXISTS suspension_case_end_date_check,
    DROP COLUMN IF EXISTS review_flagged_at,
    DROP COLUMN IF EXISTS review_flagged,
    DROP COLUMN IF EXISTS evidence_references,
    DROP COLUMN IF EXISTS end_date,
    DROP COLUMN IF EXISTS start_date,
    DROP COLUMN IF EXISTS reason_code;
