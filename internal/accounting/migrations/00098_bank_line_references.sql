-- +goose Up
-- Structured creditor references and return details captured on each bank
-- statement line. Rows loaded before these columns existed keep empty values.
ALTER TABLE accounting.bank_statement_line
    ADD COLUMN creditor_reference text NOT NULL DEFAULT '',
    ADD COLUMN return_reason_code text NOT NULL DEFAULT '',
    ADD COLUMN original_entry_reference text NOT NULL DEFAULT '',
    ADD COLUMN original_end_to_end_reference text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE accounting.bank_statement_line
    DROP COLUMN original_end_to_end_reference,
    DROP COLUMN original_entry_reference,
    DROP COLUMN return_reason_code,
    DROP COLUMN creditor_reference;
