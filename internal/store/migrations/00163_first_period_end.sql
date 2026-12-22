-- +goose Up
-- Historical registrations retain their original, start-only period facts.
ALTER TABLE type_registration ADD COLUMN first_period_end date
    CHECK (first_period_end IS NULL OR
           (first_period_start IS NOT NULL AND first_period_end >= first_period_start));

-- +goose Down
ALTER TABLE type_registration DROP COLUMN first_period_end;
