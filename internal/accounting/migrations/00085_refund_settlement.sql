-- +goose Up
GRANT UPDATE (state, revision) ON accounting.refund_payable TO civiclevy_accounting_runtime;

-- +goose Down
REVOKE UPDATE (state, revision) ON accounting.refund_payable FROM civiclevy_accounting_runtime;
