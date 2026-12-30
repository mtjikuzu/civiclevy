-- +goose Up
-- A recorded payment becomes cleared once its evidence is sent. The payment
-- reference number names the payment order the payment settles when known.
ALTER TABLE payments.payment
    DROP CONSTRAINT payment_state_check,
    ADD CONSTRAINT payment_state_check CHECK (state IN ('received', 'cleared')),
    ADD COLUMN payment_reference text,
    ADD CONSTRAINT payment_payment_reference_check
        CHECK (payment_reference IS NULL OR length(btrim(payment_reference)) > 0);

GRANT UPDATE ON payments.payment TO civiclevy_payments_runtime;

-- +goose Down
REVOKE UPDATE ON payments.payment FROM civiclevy_payments_runtime;
DELETE FROM payments.payment_part
    WHERE payment_reference IN (SELECT reference FROM payments.payment WHERE state = 'cleared');
DELETE FROM payments.payment WHERE state = 'cleared';
ALTER TABLE payments.payment
    DROP CONSTRAINT payment_payment_reference_check,
    DROP COLUMN payment_reference,
    DROP CONSTRAINT payment_state_check,
    ADD CONSTRAINT payment_state_check CHECK (state IN ('received'));
