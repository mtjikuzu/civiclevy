-- +goose Up
-- Keep earlier payment links addressable when a payer requests another one.
CREATE TABLE payments.payment_initiation (
    end_to_end_id text PRIMARY KEY CHECK (length(btrim(end_to_end_id)) > 0),
    order_reference text NOT NULL REFERENCES payments.payment_order(reference),
    bank_account text NOT NULL CHECK (length(btrim(bank_account)) > 0),
    channel text NOT NULL CHECK (length(btrim(channel)) > 0),
    amount_minor bigint NOT NULL CHECK (amount_minor > 0),
    created_at timestamptz NOT NULL,
    UNIQUE (order_reference, end_to_end_id)
);

ALTER TABLE payments.payment_order
    ADD COLUMN end_to_end_id text,
    ADD FOREIGN KEY (reference, end_to_end_id)
        REFERENCES payments.payment_initiation(order_reference, end_to_end_id);

ALTER TABLE payments.payment_initiation OWNER TO civiclevy_owner;
REVOKE ALL ON payments.payment_initiation FROM PUBLIC;
GRANT SELECT, INSERT ON payments.payment_initiation TO civiclevy_payments_runtime;

-- +goose Down
ALTER TABLE payments.payment_order DROP COLUMN end_to_end_id;
DROP TABLE payments.payment_initiation;
