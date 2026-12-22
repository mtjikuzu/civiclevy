-- +goose Up
-- Older applications have no recorded capture policy. Their views derive
-- the date from created_at and the active country pack.
ALTER TABLE party_application ADD COLUMN capture_due_date date;

-- +goose Down
ALTER TABLE party_application DROP COLUMN capture_due_date;
