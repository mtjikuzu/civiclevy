-- +goose Up
CREATE TABLE accounting.period_seal (
    period text PRIMARY KEY REFERENCES accounting.accounting_period(period),
    first_journal_id bigint REFERENCES accounting.ledger_journal(id),
    last_journal_id bigint REFERENCES accounting.ledger_journal(id),
    entry_count bigint NOT NULL CHECK (entry_count >= 0),
    content_sha256 bytea NOT NULL CHECK (octet_length(content_sha256) = 32),
    previous_sha256 bytea NOT NULL CHECK (octet_length(previous_sha256) = 32),
    CHECK ((first_journal_id IS NULL AND last_journal_id IS NULL AND entry_count = 0)
        OR (first_journal_id IS NOT NULL AND last_journal_id IS NOT NULL AND first_journal_id <= last_journal_id))
);
CREATE TRIGGER period_seal_append_only BEFORE UPDATE OR DELETE ON accounting.period_seal
    FOR EACH ROW EXECUTE FUNCTION accounting.reject_journal_mutation();
ALTER TABLE accounting.period_seal OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.period_seal FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.period_seal TO civiclevy_accounting_runtime;

-- Grant only the two fields the close workflow advances. Closed is terminal.
GRANT UPDATE (state, revision) ON accounting.accounting_period TO civiclevy_accounting_runtime;
CREATE TRIGGER period_no_reopen BEFORE UPDATE ON accounting.accounting_period
    FOR EACH ROW WHEN (OLD.state = 'closed') EXECUTE FUNCTION accounting.reject_journal_mutation();

-- The entry guard already excludes a close while an entry is being posted.
-- A bare header or additional lines on an existing entry must not change a seal either.
-- +goose StatementBegin
CREATE FUNCTION accounting.guard_sealed_journal() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    month_key text;
    period_state text;
BEGIN
    IF TG_TABLE_NAME = 'ledger_journal' THEN
        month_key := NEW.posting_period;
    ELSE
        SELECT j.posting_period INTO month_key FROM accounting.ledger_journal j
            JOIN accounting.ledger_entry e ON e.journal_id = j.id WHERE e.id = NEW.entry_id;
    END IF;
    SELECT state INTO period_state FROM accounting.accounting_period WHERE period = month_key FOR SHARE;
    IF period_state = 'closed' THEN
        RAISE EXCEPTION 'period_locked' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION accounting.guard_sealed_journal() OWNER TO civiclevy_owner;
CREATE TRIGGER journal_period BEFORE INSERT ON accounting.ledger_journal
    FOR EACH ROW EXECUTE FUNCTION accounting.guard_sealed_journal();
CREATE TRIGGER line_period BEFORE INSERT ON accounting.ledger_line
    FOR EACH ROW EXECUTE FUNCTION accounting.guard_sealed_journal();

-- +goose Down
DROP TRIGGER line_period ON accounting.ledger_line;
DROP TRIGGER journal_period ON accounting.ledger_journal;
DROP FUNCTION accounting.guard_sealed_journal();
DROP TRIGGER period_no_reopen ON accounting.accounting_period;
REVOKE UPDATE (state, revision) ON accounting.accounting_period FROM civiclevy_accounting_runtime;
DROP TABLE accounting.period_seal;
