-- +goose Up
CREATE TABLE accounting.bank_reconciliation (
    request_id bigint PRIMARY KEY REFERENCES accounting.request(id),
    reconciliation_reference text GENERATED ALWAYS AS ('BR-' || request_id::text) STORED UNIQUE,
    bank_account text NOT NULL CHECK (btrim(bank_account) <> ''),
    from_on date NOT NULL,
    to_on date NOT NULL CHECK (to_on >= from_on),
    book_balance_minor bigint NOT NULL,
    bank_balance_minor bigint NOT NULL,
    unexplained_minor bigint NOT NULL,
    items jsonb NOT NULL,
    state text NOT NULL DEFAULT 'open'
        CHECK (state IN ('open', 'reconciling', 'pending_approval', 'approved_locked')),
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0)
);
CREATE INDEX bank_reconciliation_range ON accounting.bank_reconciliation (bank_account, from_on, to_on)
    WHERE state = 'approved_locked';

ALTER TABLE accounting.bank_reconciliation OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.bank_reconciliation FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT, UPDATE (book_balance_minor, bank_balance_minor, unexplained_minor, items, state, revision)
    ON accounting.bank_reconciliation TO civiclevy_accounting_runtime;

-- Notifications can own a line before its booked statement arrives. Use the
-- sequence to find that statement, even when the value day is different.
CREATE VIEW accounting.locked_bank_line AS
    SELECT l.id FROM accounting.bank_statement_line l
    LEFT JOIN accounting.bank_statement s ON s.bank_account=l.bank_account
        AND s.sequence_no=l.sequence_no AND s.kind='statement'
    WHERE EXISTS (
        SELECT FROM accounting.bank_reconciliation b
        WHERE b.bank_account=l.bank_account AND b.state='approved_locked'
          AND (l.value_on BETWEEN b.from_on AND b.to_on
            OR s.statement_on BETWEEN b.from_on AND b.to_on
            OR EXISTS (
                SELECT FROM accounting.bank_match m
                JOIN accounting.ledger_line c ON c.id=m.ledger_line_id
                JOIN accounting.ledger_entry e ON e.id=c.entry_id
                WHERE m.statement_line_id=l.id AND e.effective_on BETWEEN b.from_on AND b.to_on
                  AND NOT EXISTS (SELECT FROM accounting.bank_match_removal r WHERE r.match_id=m.id))));
ALTER VIEW accounting.locked_bank_line OWNER TO civiclevy_owner;
GRANT SELECT ON accounting.locked_bank_line TO civiclevy_accounting_runtime;

-- A successful manual match, automatic match or explanation starts work
-- on any open statement covering the entry.
-- +goose StatementBegin
CREATE FUNCTION accounting.begin_bank_reconciliation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    UPDATE accounting.bank_reconciliation b SET state='reconciling', revision=b.revision+1
    FROM accounting.bank_statement s
    WHERE s.kind='statement' AND s.sequence_no=NEW.sequence_no AND s.bank_account=NEW.bank_account
      AND b.state='open' AND b.bank_account=s.bank_account AND s.statement_on BETWEEN b.from_on AND b.to_on;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION accounting.begin_bank_reconciliation() OWNER TO civiclevy_owner;
CREATE TRIGGER bank_reconciliation_started AFTER UPDATE OF state ON accounting.bank_statement_line
    FOR EACH ROW WHEN (NEW.state IN ('matched','explained'))
    EXECUTE FUNCTION accounting.begin_bank_reconciliation();

-- +goose Down
DROP TRIGGER bank_reconciliation_started ON accounting.bank_statement_line;
DROP FUNCTION accounting.begin_bank_reconciliation();
DROP VIEW accounting.locked_bank_line;
DROP TABLE accounting.bank_reconciliation;
