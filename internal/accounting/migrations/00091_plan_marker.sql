-- +goose Up
-- A marker records that Payments' plan is booked on one account. Later items
-- settle or unwind it, so the runtime may only insert it here.
CREATE TABLE accounting.plan_marker (
    plan_reference text PRIMARY KEY CHECK (length(btrim(plan_reference)) > 0),
    account_id bigint NOT NULL REFERENCES accounting.taxpayer_account(id),
    state text NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'settled', 'unwound')),
    activated_on date NOT NULL,
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0)
);
CREATE INDEX plan_marker_account ON accounting.plan_marker (account_id, state);

ALTER TABLE accounting.plan_marker OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.plan_marker FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT (plan_reference, account_id, activated_on)
    ON accounting.plan_marker TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.plan_marker;
