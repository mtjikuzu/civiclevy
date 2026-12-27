-- +goose Up
ALTER TABLE accounting.fiscal_year_close
    DROP CONSTRAINT fiscal_year_close_check,
    ADD CONSTRAINT fiscal_year_stage CHECK (
        (stage = 'pre_close' AND revision = 1 AND adjusted IS NULL)
        OR (stage = 'adjusting' AND revision = 2 AND adjusted IS NULL)
        OR (stage = 'adjusted' AND revision = 3 AND adjusted IS NOT NULL)
        OR (stage = 'closed_locked' AND revision = 4 AND adjusted IS NOT NULL)),
    ADD CONSTRAINT fiscal_year_journal CHECK (
        (stage = 'closed_locked') = (closing_journal_id IS NOT NULL));
GRANT UPDATE (closing_journal_id) ON accounting.fiscal_year_close TO civiclevy_accounting_runtime;

-- Periods open on demand. An unused month must not be opened after the
-- final vote. Serialize creation with the vote's lock on the year row.
-- +goose StatementBegin
CREATE FUNCTION accounting.guard_period_year() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    year_stage text;
BEGIN
    SELECT stage INTO year_stage FROM accounting.fiscal_year_close
        WHERE fiscal_year = NEW.fiscal_year FOR SHARE;
    IF year_stage = 'closed_locked' THEN
        RAISE EXCEPTION 'period_locked' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION accounting.guard_period_year() OWNER TO civiclevy_owner;
CREATE TRIGGER period_year AFTER INSERT ON accounting.accounting_period
    FOR EACH ROW EXECUTE FUNCTION accounting.guard_period_year();

-- A reversal posted to a later open period must not undo a closing entry.
-- +goose StatementBegin
CREATE FUNCTION accounting.guard_closing_reversal() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT FROM accounting.ledger_entry WHERE id = NEW.reverses_entry_id AND kind = 'closing') THEN
        RAISE EXCEPTION 'kind_not_reversible' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION accounting.guard_closing_reversal() OWNER TO civiclevy_owner;
CREATE TRIGGER closing_no_reversal BEFORE INSERT ON accounting.ledger_entry
    FOR EACH ROW WHEN (NEW.reverses_entry_id IS NOT NULL)
    EXECUTE FUNCTION accounting.guard_closing_reversal();

-- +goose Down
DROP TRIGGER closing_no_reversal ON accounting.ledger_entry;
DROP FUNCTION accounting.guard_closing_reversal();
DROP TRIGGER period_year ON accounting.accounting_period;
DROP FUNCTION accounting.guard_period_year();
REVOKE UPDATE (closing_journal_id) ON accounting.fiscal_year_close FROM civiclevy_accounting_runtime;
ALTER TABLE accounting.fiscal_year_close
    DROP CONSTRAINT fiscal_year_journal,
    DROP CONSTRAINT fiscal_year_stage,
    ADD CONSTRAINT fiscal_year_close_check CHECK (
        (stage = 'pre_close' AND revision = 1 AND adjusted IS NULL)
        OR (stage = 'adjusting' AND revision = 2 AND adjusted IS NULL)
        OR (stage = 'adjusted' AND revision = 3 AND adjusted IS NOT NULL));
