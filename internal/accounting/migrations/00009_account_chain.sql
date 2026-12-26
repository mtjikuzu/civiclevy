-- +goose Up
CREATE TABLE accounting.account_chain (
    -- Zero identifies the general chain without inventing a taxpayer.
    account_id      bigint NOT NULL CHECK (account_id >= 0),
    taxpayer_account_id bigint GENERATED ALWAYS AS (nullif(account_id, 0)) STORED
                        REFERENCES accounting.taxpayer_account(id),
    revision        integer NOT NULL CHECK (revision > 0),
    journal_id      bigint NOT NULL REFERENCES accounting.ledger_journal(id),
    previous_sha256 bytea NOT NULL CHECK (octet_length(previous_sha256) = 32),
    sha256          bytea NOT NULL CHECK (octet_length(sha256) = 32),
    PRIMARY KEY (account_id, revision),
    UNIQUE (journal_id, account_id),
    CHECK (revision <> 1 OR previous_sha256 = decode(repeat('00', 32), 'hex'))
);

CREATE TRIGGER account_chain_append_only
    BEFORE UPDATE OR DELETE ON accounting.account_chain
    FOR EACH ROW EXECUTE FUNCTION accounting.reject_journal_mutation();

ALTER TABLE accounting.account_chain OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.account_chain FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.account_chain TO civiclevy_accounting_runtime;
GRANT UPDATE (revision) ON accounting.taxpayer_account TO civiclevy_accounting_runtime;

-- +goose Down
REVOKE UPDATE (revision) ON accounting.taxpayer_account FROM civiclevy_accounting_runtime;
DROP TABLE accounting.account_chain;
