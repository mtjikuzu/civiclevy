-- +goose Up
-- A job kind may persist its start inputs and committed result alongside the
-- shared run record. Kinds that need none keep the empty object default.
ALTER TABLE accounting.job_run
    ADD COLUMN params jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(params) = 'object'),
    ADD COLUMN result jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(result) = 'object');

GRANT UPDATE (result) ON accounting.job_run TO civiclevy_accounting_runtime;

-- +goose Down
REVOKE UPDATE (result) ON accounting.job_run FROM civiclevy_accounting_runtime;
ALTER TABLE accounting.job_run DROP COLUMN result, DROP COLUMN params;
