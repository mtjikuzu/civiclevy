-- +goose Up
-- Drafts and pending proposals live on the request. Only final approval
-- consumes a version, even when several proposals share the same base.
CREATE TABLE accounting.revenue_budget (
    request_id bigint PRIMARY KEY REFERENCES accounting.request(id),
    fiscal_year integer NOT NULL CHECK (fiscal_year BETWEEN 1 AND 9999),
    version integer NOT NULL CHECK (version > 0),
    replaces_version integer,
    state text NOT NULL DEFAULT 'current' CHECK (state IN ('current', 'superseded')),
    UNIQUE (fiscal_year, version),
    FOREIGN KEY (fiscal_year, replaces_version) REFERENCES accounting.revenue_budget(fiscal_year, version),
    CHECK (coalesce(replaces_version, 0) = version - 1)
);

CREATE UNIQUE INDEX revenue_budget_current ON accounting.revenue_budget (fiscal_year)
    WHERE state = 'current';

CREATE TABLE accounting.revenue_budget_line (
    budget_id bigint NOT NULL REFERENCES accounting.revenue_budget(request_id),
    line_no integer NOT NULL CHECK (line_no > 0),
    month text NOT NULL CHECK (month ~ '^[0-9]{4}-(0[1-9]|1[0-2])$'),
    tax_type text NOT NULL CHECK (btrim(tax_type) <> ''),
    ledger_account text NOT NULL REFERENCES accounting.ledger_account(code),
    office text NOT NULL CHECK (btrim(office) <> ''),
    amount_minor bigint NOT NULL CHECK (amount_minor >= 0),
    PRIMARY KEY (budget_id, line_no),
    UNIQUE (budget_id, month, tax_type, ledger_account, office)
);

ALTER TABLE accounting.revenue_budget OWNER TO civiclevy_owner;
ALTER TABLE accounting.revenue_budget_line OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.revenue_budget, accounting.revenue_budget_line
    FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT (request_id, fiscal_year, version, replaces_version), UPDATE (state)
    ON accounting.revenue_budget TO civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.revenue_budget_line TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.revenue_budget_line;
DROP TABLE accounting.revenue_budget;
