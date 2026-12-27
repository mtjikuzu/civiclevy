-- +goose Up
-- Previously issued documents remain unsigned and byte-for-byte unchanged.
ALTER TABLE accounting.statement_issue
    ADD COLUMN credential text CHECK (credential <> '');

-- +goose Down
ALTER TABLE accounting.statement_issue DROP COLUMN credential;
