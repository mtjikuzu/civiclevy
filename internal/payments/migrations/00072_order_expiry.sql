-- +goose Up
-- Payment orders gain a part-paid and an expired state. An account order stands
-- per taxpayer account without expiry, and dated composed, plan and advance
-- orders are scanned by the daily expiry job.
ALTER TABLE payments.payment_order
    DROP CONSTRAINT payment_order_state_check,
    ADD CONSTRAINT payment_order_state_check
        CHECK (state IN ('issued', 'part_paid', 'paid', 'cancelled', 'expired'));
ALTER TABLE payments.payment_order
    ADD CONSTRAINT payment_order_account_kind_check CHECK (
        (kind = 'account' AND account_reference IS NOT NULL AND valid_until IS NULL)
        OR (kind <> 'account')
    );
CREATE UNIQUE INDEX payment_order_account_kind_idx
    ON payments.payment_order (account_reference)
    WHERE kind = 'account';
CREATE INDEX payment_order_expiry_idx
    ON payments.payment_order (valid_until, reference)
    WHERE kind IN ('composed', 'plan', 'advance')
      AND state IN ('issued', 'part_paid') AND valid_until IS NOT NULL;

-- +goose Down
DROP INDEX payments.payment_order_expiry_idx;
DROP INDEX payments.payment_order_account_kind_idx;
ALTER TABLE payments.payment_order
    DROP CONSTRAINT payment_order_account_kind_check;
DELETE FROM payments.payment_order_line
 WHERE order_reference IN (SELECT reference FROM payments.payment_order
                            WHERE state IN ('expired', 'part_paid'));
DELETE FROM payments.payment_order WHERE state IN ('expired', 'part_paid');
ALTER TABLE payments.payment_order
    DROP CONSTRAINT payment_order_state_check,
    ADD CONSTRAINT payment_order_state_check
        CHECK (state IN ('issued', 'paid', 'cancelled'));
