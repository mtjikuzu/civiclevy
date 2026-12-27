-- +goose Up
-- A4k places holds and lifts them once their end day has passed.
GRANT INSERT ON accounting.hold TO civiclevy_accounting_runtime;
GRANT UPDATE (state, effective_to, revision) ON accounting.hold TO civiclevy_accounting_runtime;
GRANT USAGE ON SEQUENCE accounting.hold_id_seq TO civiclevy_accounting_runtime;

-- +goose Down
REVOKE UPDATE (state, effective_to, revision) ON accounting.hold FROM civiclevy_accounting_runtime;
REVOKE INSERT ON accounting.hold FROM civiclevy_accounting_runtime;
REVOKE USAGE ON SEQUENCE accounting.hold_id_seq FROM civiclevy_accounting_runtime;
