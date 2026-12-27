-- +goose Up
ALTER TABLE accounting.suspense_item
    DROP CONSTRAINT suspense_item_state_check,
    ADD CONSTRAINT suspense_item_state_check
        CHECK (state IN ('unallocated', 'clearance_pending', 'cleared'));
GRANT UPDATE (state) ON accounting.suspense_item TO civiclevy_accounting_runtime;

-- A receipt held because its foreign rate was missing clears to the
-- settlement held in suspense, so an applied receipt keeps that evidence.
ALTER TABLE accounting.receipt
    DROP CONSTRAINT receipt_state_check,
    ADD CONSTRAINT receipt_state_check CHECK (
        (state = 'applied' AND credit_id IS NOT NULL AND (
            (original_currency IS NULL) = (fx_rate IS NULL)
            OR (fx_rate IS NULL AND settled_minor IS NOT NULL AND amount_minor = settled_minor)
        ))
        OR (state = 'suspense' AND credit_id IS NULL AND (
            (original_currency IS NULL) = (fx_rate IS NULL)
            OR (fx_rate IS NULL AND settled_minor IS NOT NULL AND amount_minor = settled_minor)
        ))
    );
GRANT UPDATE (state, credit_id, revision) ON accounting.receipt TO civiclevy_accounting_runtime;

GRANT UPDATE (taxpayer_reference) ON accounting.request TO civiclevy_accounting_runtime;

CREATE TABLE accounting.recalculation (
    liability_id bigint NOT NULL REFERENCES accounting.liability(id),
    from_day date NOT NULL,
    cause text NOT NULL CHECK (length(btrim(cause)) > 0),
    queued_at timestamptz NOT NULL,
    done_at timestamptz,
    CHECK (done_at IS NULL OR done_at >= queued_at)
);
CREATE INDEX recalculation_pending ON accounting.recalculation (liability_id, queued_at)
    WHERE done_at IS NULL;

ALTER TABLE accounting.recalculation OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.recalculation FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.recalculation TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.recalculation;
REVOKE UPDATE (taxpayer_reference) ON accounting.request FROM civiclevy_accounting_runtime;
REVOKE UPDATE (state, credit_id, revision) ON accounting.receipt FROM civiclevy_accounting_runtime;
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
REVOKE UPDATE (state) ON accounting.suspense_item FROM civiclevy_accounting_runtime;
ALTER TABLE accounting.suspense_item
    DROP CONSTRAINT suspense_item_state_check,
    ADD CONSTRAINT suspense_item_state_check CHECK (state = 'unallocated');
