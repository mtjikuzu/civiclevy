-- +goose Up
-- A receipt can also be held without an account, with or without translation.
-- An unquoted foreign receipt still requires the bank settlement as its amount.
ALTER TABLE accounting.receipt
    DROP CONSTRAINT receipt_state_check,
    ADD CONSTRAINT receipt_state_check CHECK (
        (state = 'applied' AND credit_id IS NOT NULL
            AND (original_currency IS NULL) = (fx_rate IS NULL))
        OR (state = 'suspense' AND credit_id IS NULL AND (
            (original_currency IS NULL) = (fx_rate IS NULL)
            OR (fx_rate IS NULL AND settled_minor IS NOT NULL AND amount_minor = settled_minor)
        ))
    );

CREATE TABLE accounting.suspense_item (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    suspense_reference text GENERATED ALWAYS AS ('SUS-' || id::text) STORED UNIQUE,
    receipt_id bigint NOT NULL UNIQUE REFERENCES accounting.receipt(id),
    amount_minor bigint NOT NULL CHECK (amount_minor > 0),
    value_on date NOT NULL,
    payer_text text,
    state text NOT NULL DEFAULT 'unallocated' CHECK (state = 'unallocated'),
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    opened_at timestamptz NOT NULL,
    alerted_at timestamptz,
    alert_run_id bigint REFERENCES accounting.job_run(id),
    CHECK ((alerted_at IS NULL) = (alert_run_id IS NULL))
);

CREATE INDEX suspense_queue ON accounting.suspense_item (value_on, id) WHERE state = 'unallocated';
CREATE INDEX suspense_unalerted ON accounting.suspense_item (id)
    WHERE state = 'unallocated' AND alerted_at IS NULL;

ALTER TABLE accounting.suspense_item OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.suspense_item FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT, UPDATE (alerted_at, alert_run_id, revision)
    ON accounting.suspense_item TO civiclevy_accounting_runtime;

-- Unquoted settlements recorded before the queue existed already have
-- journals. Carry their original dates forward without posting again.
INSERT INTO accounting.suspense_item (receipt_id, amount_minor, value_on, payer_text, opened_at)
SELECT r.id, r.amount_minor, r.value_on, r.payer_text, j.recorded_at
  FROM accounting.receipt r
  JOIN accounting.ledger_entry e ON e.id = r.entry_id
  JOIN accounting.ledger_journal j ON j.id = e.journal_id
 WHERE r.state = 'suspense' ORDER BY r.id ASC;

-- +goose Down
DROP TABLE accounting.suspense_item;
ALTER TABLE accounting.receipt
    DROP CONSTRAINT receipt_state_check,
    ADD CONSTRAINT receipt_state_check CHECK (
        (state = 'applied' AND credit_id IS NOT NULL
            AND (original_currency IS NULL) = (fx_rate IS NULL))
        OR (state = 'suspense' AND credit_id IS NULL AND fx_rate IS NULL
            AND original_currency IS NOT NULL AND settled_minor IS NOT NULL
            AND amount_minor = settled_minor)
    );
