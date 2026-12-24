-- +goose Up
-- Simulated Filing tables no longer link to the registry outbox. The event id
-- stays as a plain unique receipt key, so replay remains idempotent without a
-- foreign key crossing the module boundary.
ALTER TABLE year_end_filing_instruction
    DROP CONSTRAINT year_end_filing_instruction_event_id_fkey;
ALTER TABLE filing_registration_start
    DROP CONSTRAINT filing_registration_start_event_id_fkey;

-- +goose Down
ALTER TABLE filing_registration_start
    ADD CONSTRAINT filing_registration_start_event_id_fkey
    FOREIGN KEY (event_id) REFERENCES domain_events_outbox(event_id);
ALTER TABLE year_end_filing_instruction
    ADD CONSTRAINT year_end_filing_instruction_event_id_fkey
    FOREIGN KEY (event_id) REFERENCES domain_events_outbox(event_id);
