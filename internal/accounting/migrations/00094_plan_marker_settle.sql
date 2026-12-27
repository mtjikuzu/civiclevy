-- +goose Up
-- The last instalment to settle moves its plan from active to settled. The
-- runtime may change only the state and revision. Which plan, account and day
-- it was booked on never change.
GRANT UPDATE (state, revision) ON accounting.plan_marker TO civiclevy_accounting_runtime;

-- +goose Down
REVOKE UPDATE (state, revision) ON accounting.plan_marker FROM civiclevy_accounting_runtime;
