-- +goose Up
ALTER TABLE issued_credential ADD COLUMN valid_until date;
CREATE INDEX issued_credential_expiry ON issued_credential (kind, valid_until)
    WHERE status = 'valid' AND valid_until IS NOT NULL;

-- +goose Down
ALTER TABLE issued_credential DROP COLUMN valid_until;
