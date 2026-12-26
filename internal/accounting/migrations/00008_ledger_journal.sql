-- +goose Up
CREATE TABLE accounting.ledger_journal (
    id                bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    journal_reference text NOT NULL UNIQUE CHECK (btrim(journal_reference) <> ''),
    recorded_at       timestamptz NOT NULL,
    posting_period    text NOT NULL CHECK (posting_period ~ '^[0-9]{4}-(0[1-9]|1[0-2])$'),
    actor             text NOT NULL CHECK (btrim(actor) <> ''),
    voucher_number    text UNIQUE CHECK (voucher_number ~ '^[0-9]{2}[A-Z0-9]{2}[0-9]{6}$'),
    pack_version      text NOT NULL CHECK (btrim(pack_version) <> '')
);

CREATE TABLE accounting.ledger_entry (
    id                 bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    journal_id         bigint NOT NULL REFERENCES accounting.ledger_journal(id),
    source             text NOT NULL CHECK (btrim(source) <> ''),
    kind               text NOT NULL CHECK (btrim(kind) <> ''),
    business_reference text NOT NULL CHECK (btrim(business_reference) <> ''),
    content_sha256     text NOT NULL CHECK (content_sha256 ~ '^[0-9a-f]{64}$'),
    effective_on       date NOT NULL,
    currency           text NOT NULL CHECK (btrim(currency) <> ''),
    nil                boolean NOT NULL DEFAULT false,
    reverses_entry_id  bigint REFERENCES accounting.ledger_entry(id) CHECK (reverses_entry_id <> id),
    reason             text NOT NULL DEFAULT '',
    CONSTRAINT ledger_movement_key UNIQUE (source, kind, business_reference)
);

CREATE UNIQUE INDEX ledger_reversed_once ON accounting.ledger_entry (reverses_entry_id)
    WHERE reverses_entry_id IS NOT NULL;
CREATE INDEX ledger_entry_by_journal ON accounting.ledger_entry (journal_id, id);

CREATE TABLE accounting.ledger_line (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entry_id       bigint NOT NULL REFERENCES accounting.ledger_entry(id),
    line_no        integer NOT NULL CHECK (line_no > 0),
    ledger_account text NOT NULL REFERENCES accounting.ledger_account(code),
    side           text NOT NULL CHECK (side IN ('debit', 'credit')),
    amount_minor   bigint NOT NULL CHECK (amount_minor > 0),
    account_id     bigint REFERENCES accounting.taxpayer_account(id),
    liability_id   bigint,
    credit_id      bigint,
    component      text NOT NULL DEFAULT '',
    bank_account   text NOT NULL DEFAULT '',
    UNIQUE (entry_id, line_no)
);

-- Lock the chart row against a pack refresh until the posting commits.
-- +goose StatementBegin
CREATE FUNCTION accounting.guard_ledger_line() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM 1 FROM accounting.ledger_account
     WHERE code = NEW.ledger_account AND active AND leaf
       AND taxpayer_level = (NEW.account_id IS NOT NULL)
       FOR SHARE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'invalid chart leaf or taxpayer assignment for %', NEW.ledger_account
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER ledger_line_account
    BEFORE INSERT ON accounting.ledger_line
    FOR EACH ROW EXECUTE FUNCTION accounting.guard_ledger_line();

-- Check entries even when no lines were supplied. Check line inserts too:
-- a later insert must not bypass the guard on a previously checked entry.
-- +goose StatementBegin
CREATE FUNCTION accounting.check_ledger_entry() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    target bigint;
    is_nil boolean;
    line_count bigint;
    net numeric;
    last_debit integer;
    first_credit integer;
BEGIN
    IF TG_TABLE_NAME = 'ledger_entry' THEN
        target := NEW.id;
        is_nil := NEW.nil;
    ELSE
        target := NEW.entry_id;
        SELECT nil INTO is_nil FROM accounting.ledger_entry WHERE id = target;
    END IF;

    SELECT count(*), sum(CASE side WHEN 'debit' THEN amount_minor ELSE -amount_minor END),
           max(line_no) FILTER (WHERE side = 'debit'),
           min(line_no) FILTER (WHERE side = 'credit')
      INTO line_count, net, last_debit, first_credit
      FROM accounting.ledger_line WHERE entry_id = target;

    IF (is_nil AND line_count <> 0) OR (NOT is_nil AND line_count < 2) OR net <> 0 THEN
        RAISE EXCEPTION 'invalid line count or imbalance in entry %', target
            USING ERRCODE = 'check_violation';
    END IF;
    IF last_debit > first_credit THEN
        RAISE EXCEPTION 'debits must precede credits in entry %', target
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE CONSTRAINT TRIGGER ledger_entry_balance
    AFTER INSERT ON accounting.ledger_entry DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION accounting.check_ledger_entry();
CREATE CONSTRAINT TRIGGER ledger_line_balance
    AFTER INSERT ON accounting.ledger_line DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION accounting.check_ledger_entry();

CREATE TRIGGER ledger_journal_append_only
    BEFORE UPDATE OR DELETE ON accounting.ledger_journal
    FOR EACH ROW EXECUTE FUNCTION accounting.reject_journal_mutation();
CREATE TRIGGER ledger_entry_append_only
    BEFORE UPDATE OR DELETE ON accounting.ledger_entry
    FOR EACH ROW EXECUTE FUNCTION accounting.reject_journal_mutation();
CREATE TRIGGER ledger_line_append_only
    BEFORE UPDATE OR DELETE ON accounting.ledger_line
    FOR EACH ROW EXECUTE FUNCTION accounting.reject_journal_mutation();

ALTER TABLE accounting.ledger_journal OWNER TO civiclevy_owner;
ALTER TABLE accounting.ledger_entry OWNER TO civiclevy_owner;
ALTER TABLE accounting.ledger_line OWNER TO civiclevy_owner;
ALTER FUNCTION accounting.guard_ledger_line() OWNER TO civiclevy_owner;
ALTER FUNCTION accounting.check_ledger_entry() OWNER TO civiclevy_owner;

REVOKE ALL ON accounting.ledger_journal, accounting.ledger_entry, accounting.ledger_line
    FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.ledger_journal, accounting.ledger_entry, accounting.ledger_line
    TO civiclevy_accounting_runtime;
REVOKE ALL ON FUNCTION accounting.guard_ledger_line(), accounting.check_ledger_entry()
    FROM PUBLIC, civiclevy_runtime;
GRANT EXECUTE ON FUNCTION accounting.guard_ledger_line(), accounting.check_ledger_entry()
    TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.ledger_line;
DROP TABLE accounting.ledger_entry;
DROP TABLE accounting.ledger_journal;
DROP FUNCTION accounting.check_ledger_entry();
DROP FUNCTION accounting.guard_ledger_line();
