-- +goose Up
-- The assessed tax a posted snapshot carries that is not yet due and not yet
-- settled. It stays outside the debit and net amount until the due date (D6).
-- Earlier snapshots carried none, so they read as zero.
ALTER TABLE registration_balance_snapshot
    ADD COLUMN not_yet_due_minor bigint NOT NULL DEFAULT 0 CHECK (not_yet_due_minor >= 0);

-- +goose Down
ALTER TABLE registration_balance_snapshot DROP COLUMN not_yet_due_minor;
