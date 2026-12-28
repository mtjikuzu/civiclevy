-- +goose Up
-- Automatic matching looks up unmatched cash lines by the bank reference
-- written from a cleared payment's entry reference.
CREATE INDEX cash_reference_bank_reference
    ON accounting.cash_reference (bank_reference);

-- +goose Down
DROP INDEX accounting.cash_reference_bank_reference;
