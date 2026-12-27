-- +goose Up
CREATE TABLE accounting.account_snapshot (
    account_id bigint NOT NULL REFERENCES accounting.taxpayer_account(id),
    cutoff timestamptz NOT NULL,
    revision integer NOT NULL CHECK (revision >= 0),
    debit_minor bigint NOT NULL CHECK (debit_minor >= 0),
    credit_minor bigint NOT NULL CHECK (credit_minor >= 0),
    net_minor bigint GENERATED ALWAYS AS (debit_minor - credit_minor) STORED,
    reserved_minor bigint NOT NULL CHECK (reserved_minor >= 0),
    available_minor bigint NOT NULL CHECK (available_minor >= 0),
    collectable_arrears_minor bigint NOT NULL CHECK (collectable_arrears_minor >= 0),
    component_balances jsonb NOT NULL DEFAULT '[]'::jsonb
        CHECK (jsonb_typeof(component_balances) = 'array'),
    PRIMARY KEY (account_id, cutoff)
);

ALTER TABLE accounting.account_snapshot OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.account_snapshot FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.account_snapshot TO civiclevy_accounting_runtime;
REVOKE UPDATE, DELETE, TRUNCATE ON accounting.account_snapshot FROM civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.account_snapshot;
