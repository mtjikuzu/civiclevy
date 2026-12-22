-- +goose Up
-- Legacy cases did not retain the street address. Never infer it from a region.
ALTER TABLE transfer_case ADD COLUMN destination_address jsonb
    CHECK (destination_address IS NULL OR
           (trigger_source = 'relocation' AND district_verified AND
            destination_address @> '{"use":"physical"}'::jsonb));

-- Several moves may refer to the same onboarding application. Deduplicate
-- their replacements by transfer while preserving ordinary amendment keys.
ALTER TABLE outbound_request
    ADD COLUMN transfer text REFERENCES transfer_case(reference)
        CHECK (transfer IS NULL OR kind = 'certificate_replacement'),
    DROP CONSTRAINT outbound_request_amendment_kind_key,
    ADD CONSTRAINT outbound_request_source_kind_key UNIQUE NULLS NOT DISTINCT (amendment, kind, transfer);

-- +goose Down
ALTER TABLE outbound_request
    DROP COLUMN transfer,
    ADD CONSTRAINT outbound_request_amendment_kind_key UNIQUE (amendment, kind);
ALTER TABLE transfer_case DROP COLUMN destination_address;
