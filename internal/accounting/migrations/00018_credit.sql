-- +goose Up
CREATE TABLE accounting.credit (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    credit_reference text GENERATED ALWAYS AS ('CR-' || id::text) STORED UNIQUE,
    account_id bigint NOT NULL REFERENCES accounting.taxpayer_account(id),
    origin text NOT NULL CHECK (origin IN ('payment', 'assessment', 'advance', 'reallocation',
                                          'set_off', 'suspense_clearance', 'refund_interest')),
    origin_reference text NOT NULL CHECK (btrim(origin_reference) <> ''),
    effective_on date NOT NULL,
    period_start date,
    period_end date,
    earmark text,
    swept boolean NOT NULL DEFAULT false,
    CHECK ((period_start IS NULL AND period_end IS NULL AND origin <> 'assessment')
        OR (period_start IS NOT NULL AND period_end IS NOT NULL AND period_end > period_start)),
    UNIQUE (id, account_id)
);

CREATE UNIQUE INDEX credit_assessment_origin ON accounting.credit (origin_reference)
    WHERE origin = 'assessment';
CREATE INDEX credit_account ON accounting.credit (account_id, effective_on, id);

ALTER TABLE accounting.ledger_line
    ADD CONSTRAINT credit_line_account CHECK (credit_id IS NULL OR account_id IS NOT NULL),
    ADD CONSTRAINT credit_line_owner FOREIGN KEY (credit_id, account_id)
        REFERENCES accounting.credit (id, account_id);

CREATE TABLE accounting.credit_balance (
    credit_id bigint PRIMARY KEY REFERENCES accounting.credit(id),
    granted_minor bigint NOT NULL CHECK (granted_minor >= 0),
    spent_minor bigint NOT NULL CHECK (spent_minor BETWEEN 0 AND granted_minor)
);

-- Derive both sides exclusively from posted lines. A debit can only consume
-- an existing grant, never create a balance with a negative remainder.
-- +goose StatementBegin
CREATE FUNCTION accounting.project_credit_line() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
    IF NEW.side = 'credit' THEN
        INSERT INTO accounting.credit_balance AS b (credit_id, granted_minor, spent_minor)
        VALUES (NEW.credit_id, NEW.amount_minor, 0)
        ON CONFLICT (credit_id) DO UPDATE SET granted_minor = b.granted_minor + excluded.granted_minor;
    ELSE
        UPDATE accounting.credit_balance SET spent_minor = spent_minor + NEW.amount_minor
         WHERE credit_id = NEW.credit_id;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'credit has no grant' USING ERRCODE = 'check_violation';
        END IF;
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER project_credit_line AFTER INSERT ON accounting.ledger_line
    FOR EACH ROW WHEN (NEW.credit_id IS NOT NULL)
    EXECUTE FUNCTION accounting.project_credit_line();

-- +goose StatementBegin
CREATE FUNCTION accounting.guard_credit_balance() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' OR NEW.credit_id <> OLD.credit_id
       OR NEW.granted_minor < OLD.granted_minor OR NEW.spent_minor < OLD.spent_minor THEN
        RAISE EXCEPTION 'credit totals cannot decrease' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER credit_balance_monotone BEFORE UPDATE OR DELETE ON accounting.credit_balance
    FOR EACH ROW EXECUTE FUNCTION accounting.guard_credit_balance();

ALTER TABLE accounting.credit OWNER TO civiclevy_owner;
ALTER TABLE accounting.credit_balance OWNER TO civiclevy_owner;
ALTER FUNCTION accounting.project_credit_line() OWNER TO civiclevy_owner;
ALTER FUNCTION accounting.guard_credit_balance() OWNER TO civiclevy_owner;

REVOKE ALL ON accounting.credit, accounting.credit_balance FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.credit TO civiclevy_accounting_runtime;
GRANT SELECT ON accounting.credit_balance TO civiclevy_accounting_runtime;
REVOKE ALL ON FUNCTION accounting.project_credit_line(), accounting.guard_credit_balance()
    FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;

-- +goose Down
DROP TRIGGER project_credit_line ON accounting.ledger_line;
DROP FUNCTION accounting.project_credit_line();
DROP TABLE accounting.credit_balance;
DROP FUNCTION accounting.guard_credit_balance();
ALTER TABLE accounting.ledger_line DROP CONSTRAINT credit_line_owner, DROP CONSTRAINT credit_line_account;
DROP TABLE accounting.credit;
