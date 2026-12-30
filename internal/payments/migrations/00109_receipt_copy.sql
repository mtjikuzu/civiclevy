-- +goose Up
-- A copy of an issued receipt is recorded separately from the original with a
-- per-receipt sequence number, the pack reason code and the issuing officer.
-- The original receipt row is never changed and copies are immutable.
CREATE TABLE payments.receipt_copy (
    receipt         text        NOT NULL REFERENCES payments.receipt(number),
    copy_number     integer     NOT NULL CHECK (copy_number > 0),
    reason          text        NOT NULL CHECK (length(btrim(reason)) > 0),
    actor           text        NOT NULL CHECK (length(btrim(actor)) > 0),
    issued_at       timestamptz NOT NULL,
    PRIMARY KEY (receipt, copy_number)
);

ALTER TABLE payments.receipt_copy OWNER TO civiclevy_owner;
REVOKE ALL ON payments.receipt_copy
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.receipt_copy TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.receipt_copy;
