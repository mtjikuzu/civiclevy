-- +goose Up
-- One row names a figure a reconciliation job found differing from its source.
-- Jobs only add rows; repairing a projection is a reviewed migration.
CREATE TABLE accounting.reconciliation_difference (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_id         bigint NOT NULL REFERENCES accounting.job_run(id),
    stream         text NOT NULL CHECK (btrim(stream) <> ''),
    subject        text NOT NULL CHECK (btrim(subject) <> ''),
    side           text NOT NULL DEFAULT '' CHECK (side IN ('', 'debit', 'credit')),
    account_id     bigint REFERENCES accounting.taxpayer_account(id),
    expected_minor bigint NOT NULL,
    found_minor    bigint NOT NULL,
    state          text NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'explained')),
    UNIQUE (run_id, stream, subject, side)
);
CREATE INDEX reconciliation_difference_open_account
    ON accounting.reconciliation_difference (account_id)
    WHERE state = 'open';

ALTER TABLE accounting.reconciliation_difference OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.reconciliation_difference
    FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.reconciliation_difference TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.reconciliation_difference;
