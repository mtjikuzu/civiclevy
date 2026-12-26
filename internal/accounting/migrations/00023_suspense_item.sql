-- +goose Up
ALTER TABLE accounting.receipt
    ALTER COLUMN credit_id DROP NOT NULL,
    DROP CONSTRAINT receipt_state_check,
    ADD CONSTRAINT receipt_state_credit CHECK (
        (state = 'applied' AND credit_id IS NOT NULL) OR
        (state = 'suspense' AND credit_id IS NULL)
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

-- +goose Down
DROP TABLE accounting.suspense_item;
ALTER TABLE accounting.receipt
    DROP CONSTRAINT receipt_state_credit,
    ADD CONSTRAINT receipt_state_check CHECK (state = 'applied'),
    ALTER COLUMN credit_id SET NOT NULL;
