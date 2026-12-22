-- +goose Up
ALTER TABLE filing_schedule_projection
    DROP CONSTRAINT filing_schedule_projection_pkey,
    ADD PRIMARY KEY (registration, period);

-- +goose Down
-- Refuse a downgrade if registrations now share a tax type and month.
ALTER TABLE filing_schedule_projection
    DROP CONSTRAINT filing_schedule_projection_pkey,
    ADD PRIMARY KEY (tax_type, period);
