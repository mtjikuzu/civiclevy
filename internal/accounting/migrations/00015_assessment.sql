-- +goose Up
CREATE TABLE accounting.liability (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    liability_reference text GENERATED ALWAYS AS ('LIAB-' || id::text) STORED UNIQUE,
    account_id bigint NOT NULL REFERENCES accounting.taxpayer_account(id),
    origin text NOT NULL CHECK (origin IN ('return', 'deemed', 'plan', 'penalty', 'fee')),
    origin_reference text NOT NULL CHECK (length(btrim(origin_reference)) > 0),
    period_start date NOT NULL,
    period_end date NOT NULL CHECK (period_end > period_start),
    settlement text NOT NULL CHECK (settlement IN ('open', 'part_settled', 'settled', 'void')),
    notified_on date,
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    UNIQUE (account_id, origin, origin_reference, period_start, period_end),
    UNIQUE (id, account_id)
);

-- Filing identifies the obligation by return type and period even when a
-- deemed assessment and a filed version have different return references.
CREATE UNIQUE INDEX liability_return_period
    ON accounting.liability (account_id, origin_reference, period_start, period_end)
    WHERE origin IN ('return', 'deemed');

ALTER TABLE accounting.ledger_line
    ADD CONSTRAINT liability_line_account CHECK (liability_id IS NULL OR account_id IS NOT NULL),
    ADD CONSTRAINT liability_line_owner FOREIGN KEY (liability_id, account_id)
        REFERENCES accounting.liability (id, account_id);

CREATE TABLE accounting.liability_due_date (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    liability_id bigint NOT NULL REFERENCES accounting.liability(id),
    due_on date NOT NULL,
    statutory_due_on date NOT NULL,
    cause text NOT NULL CHECK (length(btrim(cause)) > 0),
    recorded_at timestamptz NOT NULL
);
CREATE INDEX liability_due_history ON accounting.liability_due_date (liability_id, recorded_at, id);

CREATE TABLE accounting.assessment (
    entry_id bigint PRIMARY KEY REFERENCES accounting.ledger_entry(id),
    liability_id bigint NOT NULL REFERENCES accounting.liability(id),
    return_reference text NOT NULL CHECK (length(btrim(return_reference)) > 0),
    version_no integer NOT NULL CHECK (version_no > 0),
    amount_minor bigint NOT NULL,
    filed_on date NOT NULL,
    first_filed_on date NOT NULL,
    filed_at timestamptz NOT NULL,
    days_late integer NOT NULL CHECK (days_late >= 0),
    late_filings_in_lookback integer NOT NULL CHECK (late_filings_in_lookback >= 0),
    nil boolean NOT NULL,
    deemed boolean NOT NULL,
    cause text NOT NULL CHECK (length(btrim(cause)) > 0)
);
CREATE INDEX assessment_liability ON accounting.assessment (liability_id, entry_id);

CREATE TRIGGER assessment_append_only BEFORE UPDATE OR DELETE ON accounting.assessment
    FOR EACH ROW EXECUTE FUNCTION accounting.reject_journal_mutation();
CREATE TRIGGER liability_due_date_append_only BEFORE UPDATE OR DELETE ON accounting.liability_due_date
    FOR EACH ROW EXECUTE FUNCTION accounting.reject_journal_mutation();

CREATE TABLE accounting.liability_balance (
    liability_id bigint NOT NULL REFERENCES accounting.liability(id),
    component text NOT NULL CHECK (length(btrim(component)) > 0),
    debit_minor bigint NOT NULL CHECK (debit_minor >= 0),
    credit_minor bigint NOT NULL CHECK (credit_minor >= 0),
    PRIMARY KEY (liability_id, component)
);

-- Only actual lines move the projection. The runtime cannot write totals directly.
-- +goose StatementBegin
CREATE FUNCTION accounting.project_liability_line() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
    INSERT INTO accounting.liability_balance AS b (liability_id, component, debit_minor, credit_minor)
    VALUES (NEW.liability_id, NEW.component,
            CASE WHEN NEW.side = 'debit' THEN NEW.amount_minor ELSE 0 END,
            CASE WHEN NEW.side = 'credit' THEN NEW.amount_minor ELSE 0 END)
    ON CONFLICT (liability_id, component) DO UPDATE
       SET debit_minor = b.debit_minor + excluded.debit_minor,
           credit_minor = b.credit_minor + excluded.credit_minor;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER project_liability_line AFTER INSERT ON accounting.ledger_line
    FOR EACH ROW WHEN (NEW.liability_id IS NOT NULL)
    EXECUTE FUNCTION accounting.project_liability_line();

-- +goose StatementBegin
CREATE FUNCTION accounting.guard_liability_balance() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' OR (NEW.liability_id, NEW.component) <> (OLD.liability_id, OLD.component)
       OR NEW.debit_minor < OLD.debit_minor OR NEW.credit_minor < OLD.credit_minor THEN
        RAISE EXCEPTION 'liability totals cannot decrease' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER liability_balance_monotone BEFORE UPDATE OR DELETE ON accounting.liability_balance
    FOR EACH ROW EXECUTE FUNCTION accounting.guard_liability_balance();

ALTER TABLE accounting.liability OWNER TO civiclevy_owner;
ALTER TABLE accounting.liability_due_date OWNER TO civiclevy_owner;
ALTER TABLE accounting.assessment OWNER TO civiclevy_owner;
ALTER TABLE accounting.liability_balance OWNER TO civiclevy_owner;
ALTER FUNCTION accounting.project_liability_line() OWNER TO civiclevy_owner;
ALTER FUNCTION accounting.guard_liability_balance() OWNER TO civiclevy_owner;

REVOKE ALL ON accounting.liability, accounting.liability_due_date, accounting.assessment,
    accounting.liability_balance FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.liability, accounting.liability_due_date, accounting.assessment
    TO civiclevy_accounting_runtime;
GRANT SELECT ON accounting.liability_balance TO civiclevy_accounting_runtime;
REVOKE ALL ON FUNCTION accounting.project_liability_line(), accounting.guard_liability_balance()
    FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;

-- +goose Down
DROP TRIGGER project_liability_line ON accounting.ledger_line;
DROP FUNCTION accounting.project_liability_line();
DROP TABLE accounting.liability_balance;
DROP FUNCTION accounting.guard_liability_balance();
DROP TABLE accounting.assessment;
DROP TABLE accounting.liability_due_date;
ALTER TABLE accounting.ledger_line DROP CONSTRAINT liability_line_owner, DROP CONSTRAINT liability_line_account;
DROP TABLE accounting.liability;
