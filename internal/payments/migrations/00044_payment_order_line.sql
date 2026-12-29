-- +goose Up
-- Composed orders line up open liabilities against one payment reference.
-- Plan and advance orders keep their target and validity beside the order.
ALTER TABLE payments.payment_order ALTER COLUMN liability_reference DROP NOT NULL;
ALTER TABLE payments.payment_order ALTER COLUMN account_reference DROP NOT NULL;
ALTER TABLE payments.payment_order ALTER COLUMN registration_reference DROP NOT NULL;
ALTER TABLE payments.payment_order ALTER COLUMN tax_type DROP NOT NULL;
ALTER TABLE payments.payment_order ALTER COLUMN open_by_component SET DEFAULT '{}'::jsonb;
ALTER TABLE payments.payment_order ALTER COLUMN account_revision SET DEFAULT 0;
ALTER TABLE payments.payment_order
    ADD COLUMN plan_reference text
        CONSTRAINT payment_order_plan_reference_check
        CHECK (plan_reference IS NULL OR length(btrim(plan_reference)) > 0),
    ADD COLUMN period_start date,
    ADD COLUMN period_end date,
    ADD COLUMN valid_from date,
    ADD COLUMN valid_until date;
ALTER TABLE payments.payment_order
    ADD CONSTRAINT payment_order_period_check CHECK (
        (period_start IS NULL) = (period_end IS NULL)
        AND (period_start IS NULL OR period_end > period_start)
    ),
    ADD CONSTRAINT payment_order_validity_check CHECK (
        valid_until IS NULL OR valid_from IS NULL OR valid_until >= valid_from
    ),
    ADD CONSTRAINT payment_order_plan_kind_check CHECK (
        kind <> 'plan' OR plan_reference IS NOT NULL
    );

CREATE TABLE payments.payment_order_line (
    order_reference text NOT NULL REFERENCES payments.payment_order(reference),
    line_number integer NOT NULL CHECK (line_number >= 1),
    liability_reference text NOT NULL CHECK (length(btrim(liability_reference)) > 0),
    account_reference text NOT NULL CHECK (length(btrim(account_reference)) > 0),
    registration_reference text NOT NULL CHECK (length(btrim(registration_reference)) > 0),
    tax_type text NOT NULL CHECK (length(btrim(tax_type)) > 0),
    currency text NOT NULL CHECK (length(btrim(currency)) > 0),
    amount_minor bigint NOT NULL CHECK (amount_minor > 0),
    due_date date NOT NULL,
    PRIMARY KEY (order_reference, line_number)
);

CREATE INDEX payment_order_line_liability_idx
    ON payments.payment_order_line (liability_reference);

ALTER TABLE payments.payment_order_line OWNER TO civiclevy_owner;
REVOKE ALL ON payments.payment_order_line
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.payment_order_line TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.payment_order_line;
ALTER TABLE payments.payment_order
    DROP CONSTRAINT payment_order_period_check,
    DROP CONSTRAINT payment_order_validity_check,
    DROP CONSTRAINT payment_order_plan_kind_check,
    DROP COLUMN valid_until,
    DROP COLUMN valid_from,
    DROP COLUMN period_end,
    DROP COLUMN period_start,
    DROP COLUMN plan_reference;
DELETE FROM payments.payment_order WHERE kind <> 'liability';
ALTER TABLE payments.payment_order ALTER COLUMN account_revision DROP DEFAULT;
ALTER TABLE payments.payment_order ALTER COLUMN open_by_component DROP DEFAULT;
ALTER TABLE payments.payment_order ALTER COLUMN tax_type SET NOT NULL;
ALTER TABLE payments.payment_order ALTER COLUMN registration_reference SET NOT NULL;
ALTER TABLE payments.payment_order ALTER COLUMN account_reference SET NOT NULL;
ALTER TABLE payments.payment_order ALTER COLUMN liability_reference SET NOT NULL;
