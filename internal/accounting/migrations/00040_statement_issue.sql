-- +goose Up
-- An issued statement is immutable evidence: the rendered document, its digest
-- and the recording cutoff it was fixed at are stored once.
CREATE TABLE accounting.statement_issue (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    issue_reference text NOT NULL UNIQUE CHECK (btrim(issue_reference) <> ''),
    subject text NOT NULL CHECK (btrim(subject) <> ''),
    registration_reference text NOT NULL DEFAULT '',
    statement_type text NOT NULL CHECK (statement_type IN ('interim', 'consolidated')),
    tax_type text NOT NULL DEFAULT '',
    range_from date NOT NULL,
    range_to date NOT NULL CHECK (range_to >= range_from),
    as_of date,
    cutoff timestamptz NOT NULL,
    opening_balance_minor bigint NOT NULL,
    closing_balance_minor bigint NOT NULL,
    document bytea NOT NULL CHECK (octet_length(document) > 0),
    document_sha256 text NOT NULL CHECK (document_sha256 ~ '^[0-9a-f]{64}$'),
    channel text NOT NULL CHECK (channel IN ('portal', 'email', 'post', 'print')),
    generated_by text NOT NULL CHECK (btrim(generated_by) <> ''),
    generated_at timestamptz NOT NULL,
    CHECK (statement_type = 'consolidated' OR btrim(tax_type) <> '')
);

CREATE SEQUENCE accounting.statement_issue_reference_seq;

CREATE TRIGGER statement_issue_append_only BEFORE UPDATE OR DELETE ON accounting.statement_issue
    FOR EACH ROW EXECUTE FUNCTION accounting.reject_journal_mutation();

ALTER TABLE accounting.statement_issue OWNER TO civiclevy_owner;
ALTER SEQUENCE accounting.statement_issue_reference_seq OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.statement_issue FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
REVOKE ALL ON SEQUENCE accounting.statement_issue_reference_seq FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.statement_issue TO civiclevy_accounting_runtime;
GRANT USAGE ON SEQUENCE accounting.statement_issue_reference_seq TO civiclevy_accounting_runtime;

-- +goose Down
DROP TRIGGER statement_issue_append_only ON accounting.statement_issue;
DROP SEQUENCE accounting.statement_issue_reference_seq;
DROP TABLE accounting.statement_issue;
