-- +goose Up
-- Local Filing schedule projection keyed by resumption type (tax type) and
-- monthly period. One row per period makes duplicate deliveries and restarts
-- idempotent while keeping historical periods untouched.
CREATE TABLE filing_schedule_projection (
    tax_type       text        NOT NULL CHECK (length(tax_type) > 0),
    period         text        NOT NULL CHECK (period ~ '^[0-9]{4}-(0[1-9]|1[0-2])$'),
    period_start   date        NOT NULL,
    effective_date date        NOT NULL,
    registration   text        NOT NULL CHECK (length(registration) > 0),
    event_id       text        NOT NULL CHECK (length(event_id) > 0),
    payload        jsonb       NOT NULL,
    applied_at     timestamptz NOT NULL,
    PRIMARY KEY (tax_type, period),
    CONSTRAINT filing_schedule_projection_payload_object
        CHECK (jsonb_typeof(payload) = 'object')
);

CREATE INDEX filing_schedule_projection_period_idx
    ON filing_schedule_projection (tax_type, period_start);

-- +goose Down
DROP INDEX IF EXISTS filing_schedule_projection_period_idx;
DROP TABLE IF EXISTS filing_schedule_projection;
