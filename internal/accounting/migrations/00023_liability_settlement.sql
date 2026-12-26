-- +goose Up
GRANT UPDATE (settlement, revision) ON accounting.liability TO civiclevy_accounting_runtime;

-- +goose Down
REVOKE UPDATE (settlement, revision) ON accounting.liability FROM civiclevy_accounting_runtime;
