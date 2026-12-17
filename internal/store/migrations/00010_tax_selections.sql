-- +goose Up
ALTER TABLE party_application
    ADD COLUMN selections jsonb NOT NULL DEFAULT '[]'::jsonb;

ALTER TABLE party_application
    ADD CONSTRAINT party_application_selections_array_check
    CHECK (jsonb_typeof(selections) = 'array');

-- +goose Down
ALTER TABLE party_application DROP CONSTRAINT party_application_selections_array_check;
ALTER TABLE party_application DROP COLUMN selections;
