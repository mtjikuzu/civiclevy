-- +goose Up
-- Both sides of a posting part carry its tax type, including chart-only
-- lines with no taxpayer account. Empty means no type was supplied.
ALTER TABLE accounting.ledger_line ADD COLUMN tax_type text NOT NULL DEFAULT '';

CREATE TABLE accounting.period_total (
    period text NOT NULL CHECK (period ~ '^[0-9]{4}-(0[1-9]|1[0-2])$'),
    ledger_account text NOT NULL REFERENCES accounting.ledger_account(code),
    tax_type text NOT NULL,
    debit_minor bigint NOT NULL CHECK (debit_minor >= 0),
    credit_minor bigint NOT NULL CHECK (credit_minor >= 0),
    built_through_journal_id bigint NOT NULL REFERENCES accounting.ledger_journal(id),
    PRIMARY KEY (period, ledger_account, tax_type)
);

ALTER TABLE accounting.period_total OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.period_total FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT, UPDATE (debit_minor, credit_minor, built_through_journal_id)
    ON accounting.period_total TO civiclevy_accounting_runtime;

-- Freeze the inclusive upper bound separately from the last completed page.
ALTER TABLE accounting.job_run ADD COLUMN through_journal_id bigint REFERENCES accounting.ledger_journal(id);

-- Journal IDs are allocated before commit. Writers share this lock before
-- identity allocation so a worker can wait for all lower IDs to settle.
-- +goose StatementBegin
CREATE FUNCTION accounting.lock_journal_window() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_advisory_xact_lock_shared(hashtextextended('accounting.journal_window', 0));
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

ALTER FUNCTION accounting.lock_journal_window() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION accounting.lock_journal_window() FROM PUBLIC, civiclevy_runtime;
GRANT EXECUTE ON FUNCTION accounting.lock_journal_window() TO civiclevy_accounting_runtime;
CREATE TRIGGER journal_window BEFORE INSERT ON accounting.ledger_journal
    FOR EACH STATEMENT EXECUTE FUNCTION accounting.lock_journal_window();

-- +goose Down
DROP TRIGGER journal_window ON accounting.ledger_journal;
DROP FUNCTION accounting.lock_journal_window();
ALTER TABLE accounting.job_run DROP COLUMN through_journal_id;
DROP TABLE accounting.period_total;
ALTER TABLE accounting.ledger_line DROP COLUMN tax_type;
