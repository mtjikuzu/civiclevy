-- +goose Up
CREATE TABLE accounting.cash_reference (
    line_id bigint PRIMARY KEY REFERENCES accounting.ledger_line(id),
    bank_reference text NOT NULL CHECK (bank_reference ~ '[^[:space:]]'),
    added_by text NOT NULL CHECK (added_by ~ '[^[:space:]]')
);

CREATE TRIGGER cash_reference_append_only
    BEFORE UPDATE OR DELETE ON accounting.cash_reference
    FOR EACH ROW EXECUTE FUNCTION accounting.reject_journal_mutation();

ALTER TABLE accounting.cash_reference OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.cash_reference FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.cash_reference TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.cash_reference;
