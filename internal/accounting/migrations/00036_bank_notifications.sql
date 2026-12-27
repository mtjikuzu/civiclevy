-- +goose Up
ALTER TABLE accounting.bank_statement
    ADD COLUMN kind text NOT NULL DEFAULT 'statement'
        CHECK (kind IN ('statement', 'notification', 'intraday')),
    ALTER COLUMN opening_balance_minor DROP NOT NULL,
    ALTER COLUMN closing_balance_minor DROP NOT NULL,
    ADD CONSTRAINT bank_statement_kind_balances CHECK (
        (kind = 'statement' AND opening_balance_minor IS NOT NULL AND closing_balance_minor IS NOT NULL)
        OR (kind <> 'statement' AND opening_balance_minor IS NULL AND closing_balance_minor IS NULL)
    );
ALTER TABLE accounting.bank_statement DROP CONSTRAINT bank_statement_account_sequence;
CREATE UNIQUE INDEX bank_statement_account_sequence
    ON accounting.bank_statement (bank_account, sequence_no) WHERE kind = 'statement';

ALTER TABLE accounting.bank_statement_line
    ADD COLUMN parent_line_id bigint REFERENCES accounting.bank_statement_line (id);
CREATE INDEX bank_statement_line_parent ON accounting.bank_statement_line (parent_line_id);

-- +goose Down
DELETE FROM accounting.bank_statement_line
    WHERE statement_id IN (
        SELECT id FROM accounting.bank_statement WHERE kind <> 'statement'
    );
DELETE FROM accounting.bank_statement WHERE kind <> 'statement';
DROP INDEX accounting.bank_statement_line_parent;
ALTER TABLE accounting.bank_statement_line DROP COLUMN parent_line_id;
DROP INDEX accounting.bank_statement_account_sequence;
ALTER TABLE accounting.bank_statement DROP CONSTRAINT bank_statement_kind_balances;
ALTER TABLE accounting.bank_statement
    ADD CONSTRAINT bank_statement_account_sequence UNIQUE (bank_account, sequence_no);
UPDATE accounting.bank_statement
    SET opening_balance_minor = 0 WHERE opening_balance_minor IS NULL;
UPDATE accounting.bank_statement
    SET closing_balance_minor = 0 WHERE closing_balance_minor IS NULL;
ALTER TABLE accounting.bank_statement
    ALTER COLUMN opening_balance_minor SET NOT NULL,
    ALTER COLUMN closing_balance_minor SET NOT NULL,
    DROP COLUMN kind;
