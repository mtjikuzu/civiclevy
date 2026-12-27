-- +goose Up
CREATE TABLE accounting.refund_payable (
    refund_reference text PRIMARY KEY CHECK (length(btrim(refund_reference)) > 0),
    account_id bigint NOT NULL REFERENCES accounting.taxpayer_account(id),
    amount_minor bigint NOT NULL CHECK (amount_minor > 0),
    state text NOT NULL DEFAULT 'raised' CHECK (state IN ('raised', 'settled', 'returned')),
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0)
);

ALTER TABLE accounting.refund_payable OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.refund_payable FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT (refund_reference, account_id, amount_minor)
    ON accounting.refund_payable TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.refund_payable;
