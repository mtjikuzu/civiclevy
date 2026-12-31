-- +goose Up
-- Version 2 problem reports cite the bank statement line that evidences the
-- return. Reports without bank evidence leave the reference unset.
ALTER TABLE accounting.problem_payment
    ADD COLUMN statement_line_reference text
        CHECK (statement_line_reference IS NULL OR length(btrim(statement_line_reference)) > 0);

-- +goose Down
ALTER TABLE accounting.problem_payment DROP COLUMN statement_line_reference;
