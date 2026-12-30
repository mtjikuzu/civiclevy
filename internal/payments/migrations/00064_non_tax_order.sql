-- +goose Up
-- Non-tax orders carry a pack revenue code, payer text and amount with no
-- taxpayer, account, registration or tax type. Their payment sends cleared
-- evidence whose target names the non-tax purpose and the revenue code.
ALTER TABLE payments.payment_order
    DROP CONSTRAINT payment_order_kind_check;
ALTER TABLE payments.payment_order
    ADD CONSTRAINT payment_order_kind_check
        CHECK (kind IN ('liability', 'composed', 'plan', 'advance', 'account', 'non_tax'));
ALTER TABLE payments.payment_order
    ADD COLUMN revenue_code text,
    ADD COLUMN payer_text text,
    ADD CONSTRAINT payment_order_revenue_code_check
        CHECK (revenue_code IS NULL OR length(btrim(revenue_code)) > 0),
    ADD CONSTRAINT payment_order_payer_text_check
        CHECK (payer_text IS NULL OR length(btrim(payer_text)) > 0),
    ADD CONSTRAINT payment_order_non_tax_check CHECK (
        (kind = 'non_tax'
            AND revenue_code IS NOT NULL AND payer_text IS NOT NULL
            AND amount_minor > 0
            AND liability_reference IS NULL AND account_reference IS NULL
            AND registration_reference IS NULL AND tax_type IS NULL)
        OR
        (kind <> 'non_tax' AND revenue_code IS NULL AND payer_text IS NULL)
    );

-- +goose Down
DELETE FROM payments.payment_order WHERE kind = 'non_tax';
ALTER TABLE payments.payment_order
    DROP CONSTRAINT payment_order_non_tax_check,
    DROP CONSTRAINT payment_order_payer_text_check,
    DROP CONSTRAINT payment_order_revenue_code_check,
    DROP COLUMN payer_text,
    DROP COLUMN revenue_code;
ALTER TABLE payments.payment_order
    DROP CONSTRAINT payment_order_kind_check;
ALTER TABLE payments.payment_order
    ADD CONSTRAINT payment_order_kind_check
        CHECK (kind IN ('liability', 'composed', 'plan', 'advance', 'account'));
