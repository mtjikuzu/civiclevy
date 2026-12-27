-- +goose Up
GRANT UPDATE (done_at) ON accounting.recalculation TO civiclevy_accounting_runtime;

-- +goose Down
REVOKE UPDATE (done_at) ON accounting.recalculation FROM civiclevy_accounting_runtime;
