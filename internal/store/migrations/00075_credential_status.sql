-- +goose Up
-- Reserve the bit before signing. Never recycle a position after rollback.
CREATE SEQUENCE credential_status_index MINVALUE 0 START 0;
ALTER TABLE issued_credential ADD COLUMN status_index bigint UNIQUE CHECK (status_index >= 0);
ALTER SEQUENCE credential_status_index OWNED BY issued_credential.status_index;
UPDATE issued_credential SET status_index = nextval('credential_status_index') WHERE length(credential) > 0;

-- +goose Down
ALTER TABLE issued_credential DROP COLUMN status_index;
