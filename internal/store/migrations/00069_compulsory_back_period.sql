-- +goose Up
-- Compulsory back-period projection: carries the existing TIN through the
-- approved Filing start and records one simulated Filing period per statutory
-- month from the approved effective date.
ALTER TABLE filing_registration_start
    ADD COLUMN tin text NOT NULL DEFAULT '';

CREATE TABLE filing_back_period (
    registration   text        NOT NULL CHECK (length(registration) > 0),
    period         text        NOT NULL CHECK (period ~ '^[0-9]{4}-(0[1-9]|1[0-2])$'),
    tax_type       text        NOT NULL CHECK (length(tax_type) > 0),
    taxpayer       text        NOT NULL CHECK (length(taxpayer) > 0),
    tin            text        NOT NULL DEFAULT '',
    period_start   date        NOT NULL,
    period_end     date        NOT NULL,
    effective_date date        NOT NULL,
    event_id       text        NOT NULL CHECK (length(event_id) > 0),
    payload        jsonb       NOT NULL,
    applied_at     timestamptz NOT NULL,
    PRIMARY KEY (registration, period),
    CONSTRAINT filing_back_period_payload_object
        CHECK (jsonb_typeof(payload) = 'object'),
    CONSTRAINT filing_back_period_bounds_check
        CHECK (period_start <= period_end AND period_start >= effective_date)
);

CREATE INDEX filing_back_period_taxpayer_idx
    ON filing_back_period (taxpayer, effective_date);

-- +goose Down
DROP INDEX IF EXISTS filing_back_period_taxpayer_idx;
DROP TABLE IF EXISTS filing_back_period;
ALTER TABLE filing_registration_start
    DROP COLUMN IF EXISTS tin;
