-- +goose Up
-- Accounting's latest reported state of one liability, keyed by the liability
-- reference and ordered by the account revision carried on its event.
CREATE TABLE payments.liability_fact (
    liability_reference text PRIMARY KEY CHECK (length(btrim(liability_reference)) > 0),
    account_reference text NOT NULL CHECK (length(btrim(account_reference)) > 0),
    registration_reference text NOT NULL CHECK (length(btrim(registration_reference)) > 0),
    tax_type text NOT NULL CHECK (length(btrim(tax_type)) > 0),
    currency text NOT NULL CHECK (length(btrim(currency)) > 0),
    origin text NOT NULL CHECK (origin IN ('return', 'deemed', 'plan', 'plan_acceleration', 'penalty', 'fee')),
    period_start date NOT NULL,
    period_end date NOT NULL,
    due_date date NOT NULL,
    settlement text NOT NULL CHECK (settlement IN ('open', 'part_settled', 'settled', 'void')),
    open_by_component jsonb NOT NULL CHECK (jsonb_typeof(open_by_component) = 'object'),
    revision integer NOT NULL CHECK (revision >= 0)
);

ALTER TABLE payments.liability_fact OWNER TO civiclevy_owner;
REVOKE ALL ON payments.liability_fact FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON payments.liability_fact TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.liability_fact;
