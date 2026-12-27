-- +goose Up
GRANT INSERT (parent_request_id, state, voucher_number)
    ON accounting.request TO civiclevy_accounting_runtime;
CREATE UNIQUE INDEX one_set_off_per_refund ON accounting.request (parent_request_id)
    WHERE kind='set_off';

-- An approval with no eligible debt is final too. A replay must not
-- spend the reservation on debt incurred after that decision.
CREATE TABLE accounting.refund_set_off (
    refund_id bigint PRIMARY KEY REFERENCES accounting.request(id),
    child_id bigint UNIQUE REFERENCES accounting.request(id),
    checked_at timestamptz NOT NULL
);
ALTER TABLE accounting.refund_set_off OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.refund_set_off FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.refund_set_off TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.refund_set_off;
DROP INDEX accounting.one_set_off_per_refund;
REVOKE INSERT (parent_request_id, state, voucher_number)
    ON accounting.request FROM civiclevy_accounting_runtime;
