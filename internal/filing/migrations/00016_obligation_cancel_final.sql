-- +goose Up
-- Closure makes earlier cancellations final so a later registry fact can never
-- restore a period that belonged to a closed registration or taxpayer.
ALTER TABLE filing.obligation ADD COLUMN cancel_final boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE filing.obligation DROP COLUMN cancel_final;
