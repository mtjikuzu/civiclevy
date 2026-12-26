-- +goose Up
CREATE TABLE accounting.accounting_period (
    period      text PRIMARY KEY CHECK (period ~ '^[0-9]{4}-(0[1-9]|1[0-2])$'),
    fiscal_year integer NOT NULL CHECK (fiscal_year BETWEEN 1 AND 9999),
    state       text NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'closing', 'closed')),
    revision    integer NOT NULL DEFAULT 1 CHECK (revision > 0)
);

-- A shared row lock allows simultaneous postings but excludes a change of
-- state until commit. Only the owner can take this lock without giving the
-- posting role permission to update a period.
-- +goose StatementBegin
CREATE FUNCTION accounting.guard_posting_period() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
    PERFORM 1
      FROM accounting.ledger_journal j
      JOIN accounting.accounting_period p ON p.period = j.posting_period
     WHERE j.id = NEW.journal_id AND p.state IN ('open', 'closing')
       FOR SHARE OF p;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'period_locked' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER ledger_entry_period
    BEFORE INSERT ON accounting.ledger_entry
    FOR EACH ROW EXECUTE FUNCTION accounting.guard_posting_period();

ALTER TABLE accounting.accounting_period OWNER TO civiclevy_owner;
ALTER FUNCTION accounting.guard_posting_period() OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.accounting_period FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT (period, fiscal_year) ON accounting.accounting_period TO civiclevy_accounting_runtime;
REVOKE ALL ON FUNCTION accounting.guard_posting_period() FROM PUBLIC, civiclevy_runtime;
GRANT EXECUTE ON FUNCTION accounting.guard_posting_period() TO civiclevy_accounting_runtime;

-- +goose Down
DROP TRIGGER ledger_entry_period ON accounting.ledger_entry;
DROP FUNCTION accounting.guard_posting_period();
DROP TABLE accounting.accounting_period;
