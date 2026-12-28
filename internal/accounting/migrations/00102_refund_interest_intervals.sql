-- +goose Up
-- Version 2 of refund_interest_due names dated intervals. Keep every accepted
-- interval list beside the payable revision that credited it.
CREATE TABLE accounting.refund_interest_interval (
    refund_reference text NOT NULL REFERENCES accounting.refund_payable(refund_reference),
    revision integer NOT NULL CHECK (revision > 0),
    position integer NOT NULL CHECK (position > 0),
    from_day date NOT NULL,
    to_day date NOT NULL CHECK (to_day >= from_day),
    PRIMARY KEY (refund_reference, revision, position)
);

ALTER TABLE accounting.refund_interest_interval OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.refund_interest_interval FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.refund_interest_interval TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.refund_interest_interval;
