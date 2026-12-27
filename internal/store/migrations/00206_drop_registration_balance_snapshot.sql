-- +goose Up
-- The registry reads every balance from the Accounting journal. Nothing in
-- the service ever pushed a snapshot to the registry, so the table that held
-- them and the route that filled it are retired.
DROP TABLE IF EXISTS registry.registration_balance_snapshot;

-- +goose Down
-- Restore the retired table only for rolling this migration back.
CREATE TABLE registry.registration_balance_snapshot (
    id bigserial PRIMARY KEY,
    registration text NOT NULL REFERENCES registry.type_registration(reference),
    tax_type text NOT NULL,
    currency text NOT NULL CHECK (length(btrim(currency)) > 0),
    cutoff timestamptz NOT NULL,
    source_revision text NOT NULL CHECK (length(btrim(source_revision)) > 0),
    debit_minor bigint NOT NULL CHECK (debit_minor >= 0),
    credit_minor bigint NOT NULL CHECK (credit_minor >= 0),
    reserved_credit_minor bigint NOT NULL CHECK (reserved_credit_minor >= 0),
    active_plan text NOT NULL DEFAULT '',
    unpaid boolean NOT NULL DEFAULT false,
    payment_notice_date date,
    actor text NOT NULL,
    request_id text NOT NULL,
    received_at timestamptz NOT NULL,
    not_yet_due_minor bigint NOT NULL DEFAULT 0 CHECK (not_yet_due_minor >= 0),
    UNIQUE (registration, currency, source_revision),
    CHECK (reserved_credit_minor <= GREATEST(credit_minor - debit_minor, 0))
);
CREATE INDEX registration_balance_snapshot_latest
    ON registry.registration_balance_snapshot (registration, currency, id DESC);
CREATE TRIGGER protect_registration_balance_snapshot BEFORE UPDATE OR DELETE ON registry.registration_balance_snapshot
    FOR EACH ROW EXECUTE FUNCTION core.reject_history_record_mutation();
ALTER TABLE registry.registration_balance_snapshot OWNER TO civiclevy_owner;
GRANT SELECT, INSERT ON registry.registration_balance_snapshot TO civiclevy_runtime;
