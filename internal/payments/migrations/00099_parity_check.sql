-- +goose Up
-- Keep the original posting outcome when its receipt is reversed.
ALTER TABLE payments.payment_part_outcome
    ADD COLUMN reversal_journal text CHECK (length(btrim(reversal_journal)) > 0);

CREATE INDEX cleared_payment_by_day ON payments.payment (value_on, bank_account)
    WHERE state = 'cleared';

CREATE TABLE payments.parity_check (
    day                 date NOT NULL,
    bank_account        text NOT NULL CHECK (length(btrim(bank_account)) > 0),
    currency            text NOT NULL CHECK (length(btrim(currency)) > 0),
    state               text NOT NULL CHECK (state IN ('equal', 'different')),
    payments_total      jsonb NOT NULL CHECK (jsonb_typeof(payments_total) = 'object'),
    ledger_total        jsonb NOT NULL CHECK (jsonb_typeof(ledger_total) = 'object'),
    difference          numeric NOT NULL,
    references_compared boolean NOT NULL,
    payments_only       jsonb NOT NULL CHECK (jsonb_typeof(payments_only) = 'array'),
    ledger_only         jsonb NOT NULL CHECK (jsonb_typeof(ledger_only) = 'array'),
    checked_at          timestamptz NOT NULL,
    run_id              bigint NOT NULL REFERENCES payments.job_run(id),
    revision            integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    PRIMARY KEY (day, bank_account),
    CHECK (state = 'equal' OR references_compared),
    CHECK (state = 'different' OR (difference = 0 AND payments_total = ledger_total
        AND payments_only = '[]' AND ledger_only = '[]'))
);

ALTER TABLE payments.parity_check OWNER TO civiclevy_owner;
REVOKE ALL ON payments.parity_check FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT, UPDATE ON payments.parity_check TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.parity_check;
DROP INDEX payments.cleared_payment_by_day;
ALTER TABLE payments.payment_part_outcome DROP COLUMN reversal_journal;
