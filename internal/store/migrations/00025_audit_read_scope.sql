-- +goose Up
ALTER TABLE audit_record
    ADD COLUMN scope text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE audit_record DROP COLUMN scope;
