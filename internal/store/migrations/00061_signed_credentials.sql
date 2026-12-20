-- +goose Up
-- Signed W3C Verifiable Credential 2.0 records attach to issued
-- credentials so invalidation and replacement keep one lifecycle. Existing
-- unsigned rows default to empty signed columns.
ALTER TABLE issued_credential
    ADD COLUMN IF NOT EXISTS issuance_key text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS registration_reference text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS effective_date date,
    ADD COLUMN IF NOT EXISTS key_id text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS credential text NOT NULL DEFAULT '';

CREATE UNIQUE INDEX issued_credential_issuance_key_idx
    ON issued_credential (issuance_key)
    WHERE issuance_key <> '';

CREATE UNIQUE INDEX issued_credential_signed_serial_idx
    ON issued_credential (serial)
    WHERE credential <> '' AND serial <> '';

-- +goose Down
DROP INDEX IF EXISTS issued_credential_signed_serial_idx;
DROP INDEX IF EXISTS issued_credential_issuance_key_idx;
ALTER TABLE issued_credential
    DROP COLUMN IF EXISTS credential,
    DROP COLUMN IF EXISTS key_id,
    DROP COLUMN IF EXISTS effective_date,
    DROP COLUMN IF EXISTS registration_reference,
    DROP COLUMN IF EXISTS issuance_key;