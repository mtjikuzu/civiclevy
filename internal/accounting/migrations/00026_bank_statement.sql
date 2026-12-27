-- +goose Up
CREATE TABLE accounting.bank_statement (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    statement_reference text GENERATED ALWAYS AS ('BS-' || id::text) STORED UNIQUE,
    bank_account text NOT NULL CHECK (btrim(bank_account) <> ''),
    sequence_no integer NOT NULL CHECK (sequence_no >= 1),
    statement_on date NOT NULL,
    file_sha256 text NOT NULL CHECK (file_sha256 ~ '^[0-9a-f]{64}$'),
    opening_balance_minor bigint NOT NULL,
    closing_balance_minor bigint NOT NULL,
    state text NOT NULL DEFAULT 'loaded' CHECK (state IN ('loaded')),
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    CONSTRAINT bank_statement_account_sequence UNIQUE (bank_account, sequence_no),
    CONSTRAINT bank_statement_account_file UNIQUE (bank_account, file_sha256),
    CONSTRAINT bank_statement_identity UNIQUE (id, bank_account, sequence_no)
);

CREATE TABLE accounting.bank_statement_line (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    statement_id bigint NOT NULL,
    bank_account text NOT NULL CHECK (btrim(bank_account) <> ''),
    sequence_no integer NOT NULL CHECK (sequence_no >= 1),
    entry_reference text NOT NULL CHECK (btrim(entry_reference) <> ''),
    value_on date NOT NULL,
    amount_minor bigint NOT NULL,
    reference_text text NOT NULL DEFAULT '',
    state text NOT NULL DEFAULT 'unmatched' CHECK (state IN ('unmatched')),
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    CONSTRAINT bank_statement_line_statement_fk FOREIGN KEY (statement_id, bank_account, sequence_no)
        REFERENCES accounting.bank_statement (id, bank_account, sequence_no),
    CONSTRAINT bank_statement_line_entry_key UNIQUE (bank_account, sequence_no, entry_reference)
);

ALTER TABLE accounting.bank_statement OWNER TO civiclevy_owner;
ALTER TABLE accounting.bank_statement_line OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.bank_statement, accounting.bank_statement_line
    FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.bank_statement, accounting.bank_statement_line
    TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.bank_statement_line;
DROP TABLE accounting.bank_statement;
