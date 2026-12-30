-- +goose Up
-- The last committed line id for each bank account is its matching cursor.
CREATE TABLE payments.bank_line (
    bank_account text NOT NULL CHECK (length(btrim(bank_account)) > 0),
    ledger_line_id bigint NOT NULL CHECK (ledger_line_id > 0),
    entry_reference text NOT NULL CHECK (length(btrim(entry_reference)) > 0),
    value_on date NOT NULL,
    amount_minor bigint NOT NULL,
    outcome text NOT NULL CHECK (outcome IN ('matched', 'unmatched', 'return', 'ignored')),
    reason text CHECK (length(btrim(reason)) > 0),
    payment_reference text REFERENCES payments.payment(reference),
    pack_version text NOT NULL CHECK (length(btrim(pack_version)) > 0),
    job_run_id bigint NOT NULL REFERENCES payments.job_run(id),
    recorded_at timestamptz NOT NULL,
    PRIMARY KEY (bank_account, ledger_line_id),
    CHECK ((outcome = 'matched') = (payment_reference IS NOT NULL)),
    CHECK ((outcome = 'unmatched') = (reason IS NOT NULL)),
    CHECK ((outcome IN ('return', 'ignored')) = (amount_minor < 0))
);

ALTER TABLE payments.bank_line OWNER TO civiclevy_owner;
REVOKE ALL ON payments.bank_line FROM PUBLIC;
GRANT SELECT, INSERT ON payments.bank_line TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.bank_line;
