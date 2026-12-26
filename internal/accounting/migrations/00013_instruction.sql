-- +goose Up
CREATE TABLE accounting.instruction (
    source         text NOT NULL CHECK (btrim(source) <> ''),
    message        text NOT NULL CHECK (btrim(message) <> ''),
    reference      text NOT NULL CHECK (btrim(reference) <> ''),
    content_sha256 text NOT NULL CHECK (content_sha256 ~ '^[0-9a-f]{64}$'),
    journal_id     bigint NOT NULL REFERENCES accounting.ledger_journal(id),
    applied_at     timestamptz NOT NULL,
    PRIMARY KEY (source, message, reference)
);

-- Refused attempts are evidence only. They never reserve an instruction key.
CREATE TABLE accounting.instruction_refusal (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    source     text NOT NULL CHECK (btrim(source) <> ''),
    message    text NOT NULL CHECK (btrim(message) <> ''),
    reference  text NOT NULL CHECK (btrim(reference) <> ''),
    reason     text NOT NULL CHECK (btrim(reason) <> ''),
    refused_at timestamptz NOT NULL
);

CREATE TRIGGER instruction_append_only
    BEFORE UPDATE OR DELETE ON accounting.instruction
    FOR EACH ROW EXECUTE FUNCTION accounting.reject_journal_mutation();
CREATE TRIGGER instruction_refusal_append_only
    BEFORE UPDATE OR DELETE ON accounting.instruction_refusal
    FOR EACH ROW EXECUTE FUNCTION accounting.reject_journal_mutation();

ALTER TABLE accounting.instruction OWNER TO civiclevy_owner;
ALTER TABLE accounting.instruction_refusal OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.instruction, accounting.instruction_refusal
    FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.instruction, accounting.instruction_refusal
    TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.instruction_refusal;
DROP TABLE accounting.instruction;
