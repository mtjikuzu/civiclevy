-- +goose Up
-- A terminated plan raises one liability for its unpaid capital. It has its own
-- origin so that statutory charges, which skip instalment liabilities of origin
-- plan, run on it.
ALTER TABLE accounting.liability DROP CONSTRAINT liability_origin_check,
    ADD CONSTRAINT liability_origin_check
        CHECK (origin IN ('return', 'deemed', 'plan', 'plan_acceleration', 'penalty', 'fee'));

-- Terminating a plan moves its marker from active to unwound.
GRANT UPDATE (state, revision) ON accounting.plan_marker TO civiclevy_accounting_runtime;

-- +goose Down
REVOKE UPDATE (state, revision) ON accounting.plan_marker FROM civiclevy_accounting_runtime;
ALTER TABLE accounting.liability DROP CONSTRAINT liability_origin_check,
    ADD CONSTRAINT liability_origin_check
        CHECK (origin IN ('return', 'deemed', 'plan', 'penalty', 'fee'));
