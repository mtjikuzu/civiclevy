-- +goose Up
-- A mobile money callback carries the payer's paying number. Keep it sealed
-- beside the payment so receipt notices can reach that number without storing
-- it in clear text.
ALTER TABLE payments.payment
    ADD COLUMN payer_number_cipher bytea
    CHECK (payer_number_cipher IS NULL OR octet_length(payer_number_cipher) > 0);

-- +goose Down
ALTER TABLE payments.payment DROP COLUMN payer_number_cipher;
