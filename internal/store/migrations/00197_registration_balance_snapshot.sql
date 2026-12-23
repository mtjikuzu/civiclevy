-- +goose Up
-- Dated balance snapshots posted by the simulated Accounting module. Rows are
-- append-only: the latest post for a registration and currency supersedes the
-- earlier ones, and a source revision identifies one post for replay.
CREATE TABLE registration_balance_snapshot (
    id bigserial PRIMARY KEY,
    registration text NOT NULL REFERENCES type_registration(reference),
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
    UNIQUE (registration, currency, source_revision),
    CHECK (reserved_credit_minor <= GREATEST(credit_minor - debit_minor, 0))
);
CREATE INDEX registration_balance_snapshot_latest
    ON registration_balance_snapshot (registration, currency, id DESC);
CREATE TRIGGER protect_registration_balance_snapshot BEFORE UPDATE OR DELETE ON registration_balance_snapshot
    FOR EACH ROW EXECUTE FUNCTION reject_history_record_mutation();

-- +goose Down
DROP TABLE registration_balance_snapshot;
