-- +goose Up
-- Transitional stub-period instructions produced by the local Filing consumer
-- from approved year end change outbox events. The deterministic reference
-- and the event id unique key make outbox replay idempotent.
CREATE TABLE year_end_filing_instruction (
    reference         text        PRIMARY KEY CHECK (length(reference) > 0),
    event_id          text        NOT NULL UNIQUE REFERENCES domain_events_outbox(event_id),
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
    ON year_end_filing_instruction (taxpayer, created_at, reference);

-- +goose Down
DROP INDEX IF EXISTS year_end_filing_instruction_taxpayer_idx;
DROP TABLE IF EXISTS year_end_filing_instruction;
