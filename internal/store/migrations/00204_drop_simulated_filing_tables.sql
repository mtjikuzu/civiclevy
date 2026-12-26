-- +goose Up
-- Real Filing now answers the registry's checks and owns derived periods and
-- schedules. The simulated Filing consumers and their four registry-side
-- tables are retired; the registry keeps publishing its version 1
-- instructions in its own four tables until the later registry item retires
-- them.
DROP TABLE IF EXISTS registry.filing_back_period;
DROP TABLE IF EXISTS registry.filing_registration_start;
DROP TABLE IF EXISTS registry.year_end_filing_instruction;
DROP TABLE IF EXISTS registry.filing_schedule_projection;

-- +goose Down
-- Restore the retired simulation tables only for rolling this migration back.
CREATE TABLE registry.filing_schedule_projection (
    tax_type       text        NOT NULL CHECK (length(tax_type) > 0),
    period         text        NOT NULL CHECK (period ~ '^[0-9]{4}-(0[1-9]|1[0-2])$'),
    period_start   date        NOT NULL,
    effective_date date        NOT NULL,
    registration   text        NOT NULL CHECK (length(registration) > 0),
    event_id       text        NOT NULL CHECK (length(event_id) > 0),
    payload        jsonb       NOT NULL,
    applied_at     timestamptz NOT NULL,
    PRIMARY KEY (registration, period),
    CONSTRAINT filing_schedule_projection_payload_object
        CHECK (jsonb_typeof(payload) = 'object')
);
CREATE INDEX filing_schedule_projection_period_idx
    ON registry.filing_schedule_projection (tax_type, period_start);

CREATE TABLE registry.year_end_filing_instruction (
    reference         text        PRIMARY KEY CHECK (length(reference) > 0),
    event_id          text        NOT NULL UNIQUE,
    amendment         text        NOT NULL CHECK (length(amendment) > 0),
    taxpayer          text        NOT NULL CHECK (length(taxpayer) > 0),
    previous_year_end text        NOT NULL CHECK (previous_year_end ~ '^[0-9]{2}-[0-9]{2}$'),
    new_year_end      text        NOT NULL CHECK (new_year_end ~ '^[0-9]{2}-[0-9]{2}$'),
    taxpayer_revision integer     NOT NULL CHECK (taxpayer_revision >= 1),
    instruction       text        NOT NULL CHECK (instruction IN ('stub_period')),
    payload           jsonb       NOT NULL,
    created_at        timestamptz NOT NULL,
    CONSTRAINT year_end_filing_instruction_payload_object
        CHECK (jsonb_typeof(payload) = 'object')
);
CREATE INDEX year_end_filing_instruction_taxpayer_idx
    ON registry.year_end_filing_instruction (taxpayer, created_at, reference);

CREATE TABLE registry.filing_registration_start (
    reference      text        PRIMARY KEY CHECK (length(reference) > 0),
    event_id       text        NOT NULL UNIQUE,
    application    text        NOT NULL DEFAULT '',
    registration   text        NOT NULL CHECK (length(registration) > 0),
    taxpayer       text        NOT NULL CHECK (length(taxpayer) > 0),
    tax_type       text        NOT NULL CHECK (length(tax_type) > 0),
    effective_date date        NOT NULL,
    payload        jsonb       NOT NULL,
    applied_at     timestamptz NOT NULL,
    tin            text        NOT NULL DEFAULT '',
    CONSTRAINT filing_registration_start_payload_object
        CHECK (jsonb_typeof(payload) = 'object'),
    CONSTRAINT filing_registration_start_registration_key UNIQUE (registration)
);
CREATE INDEX filing_registration_start_taxpayer_idx
    ON registry.filing_registration_start (taxpayer, effective_date, registration);

CREATE TABLE registry.filing_back_period (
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
    ON registry.filing_back_period (taxpayer, effective_date);

ALTER TABLE registry.filing_schedule_projection OWNER TO civiclevy_owner;
ALTER TABLE registry.year_end_filing_instruction OWNER TO civiclevy_owner;
ALTER TABLE registry.filing_registration_start OWNER TO civiclevy_owner;
ALTER TABLE registry.filing_back_period OWNER TO civiclevy_owner;
GRANT SELECT, INSERT ON registry.filing_schedule_projection, registry.year_end_filing_instruction,
    registry.filing_registration_start, registry.filing_back_period TO civiclevy_runtime;
