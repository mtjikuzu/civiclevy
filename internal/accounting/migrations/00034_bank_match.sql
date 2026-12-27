-- +goose Up
CREATE TABLE accounting.bank_match (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    statement_line_id bigint NOT NULL REFERENCES accounting.bank_statement_line(id),
    ledger_line_id bigint NOT NULL REFERENCES accounting.ledger_line(id),
    method text NOT NULL CHECK (method IN ('automatic', 'manual')),
    actor text NOT NULL CHECK (actor ~ '[^[:space:]]'),
    CONSTRAINT bank_match_statement_line_key UNIQUE (statement_line_id),
    CONSTRAINT bank_match_ledger_line_key UNIQUE (ledger_line_id)
);

CREATE TRIGGER bank_match_append_only
    BEFORE UPDATE OR DELETE ON accounting.bank_match
    FOR EACH ROW EXECUTE FUNCTION accounting.reject_journal_mutation();

ALTER TABLE accounting.bank_match OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.bank_match FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.bank_match TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.bank_match;
