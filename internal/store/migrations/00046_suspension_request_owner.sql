-- +goose Up
-- Owner-submitted suspension requests persist the owning principal so the
-- acknowledgement and monitor notices keep their recipient after restart.
ALTER TABLE type_registration_status_request
    ADD COLUMN IF NOT EXISTS owner text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE type_registration_status_request
    DROP COLUMN IF EXISTS owner;
