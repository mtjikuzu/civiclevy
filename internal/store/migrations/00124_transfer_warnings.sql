-- +goose Up
ALTER TABLE transfer_case
    ADD COLUMN handover_warnings jsonb NOT NULL DEFAULT '[]'
        CHECK (jsonb_typeof(handover_warnings) = 'array');

-- +goose Down
ALTER TABLE transfer_case DROP COLUMN handover_warnings;
