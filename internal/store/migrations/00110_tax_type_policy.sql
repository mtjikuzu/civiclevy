-- +goose Up
ALTER TABLE type_registration
    ADD COLUMN provisional boolean NOT NULL DEFAULT false,
    ADD COLUMN request_batch text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE type_registration DROP COLUMN request_batch, DROP COLUMN provisional;
