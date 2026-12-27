-- +goose Up
ALTER TABLE accounting.bank_statement_line DROP CONSTRAINT bank_statement_line_state_check;
UPDATE accounting.bank_statement_line SET state = 'unexplained' WHERE state = 'unmatched';
ALTER TABLE accounting.bank_statement_line ALTER COLUMN state SET DEFAULT 'unexplained';
ALTER TABLE accounting.bank_statement_line
    ADD CONSTRAINT bank_statement_line_state_check
        CHECK (state IN ('unexplained', 'matched', 'explained')),
    ADD COLUMN explained_reason text,
    ADD COLUMN explained_by text,
    ADD CONSTRAINT bank_statement_line_explained_reason_blank
        CHECK (explained_reason IS NULL OR explained_reason ~ '[^[:space:]]'),
    ADD CONSTRAINT bank_statement_line_explained_by_blank
        CHECK (explained_by IS NULL OR explained_by ~ '[^[:space:]]'),
    ADD CONSTRAINT bank_statement_line_explained_pair
        CHECK ((state = 'explained') = (explained_reason IS NOT NULL)),
    ADD CONSTRAINT bank_statement_line_explained_actor
        CHECK ((explained_reason IS NULL) = (explained_by IS NULL));
GRANT UPDATE (state, revision, explained_reason, explained_by)
    ON accounting.bank_statement_line TO civiclevy_accounting_runtime;

ALTER TABLE accounting.bank_match
    DROP CONSTRAINT bank_match_statement_line_key,
    DROP CONSTRAINT bank_match_ledger_line_key;

CREATE TABLE accounting.bank_match_removal (
    match_id bigint PRIMARY KEY REFERENCES accounting.bank_match(id),
    actor text NOT NULL CHECK (actor ~ '[^[:space:]]')
);

CREATE TRIGGER bank_match_removal_append_only
    BEFORE UPDATE OR DELETE ON accounting.bank_match_removal
    FOR EACH ROW EXECUTE FUNCTION accounting.reject_journal_mutation();

ALTER TABLE accounting.bank_match_removal OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.bank_match_removal FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.bank_match_removal TO civiclevy_accounting_runtime;

-- +goose StatementBegin
CREATE FUNCTION accounting.guard_live_bank_match() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM accounting.bank_match m
        WHERE m.ledger_line_id = NEW.ledger_line_id
          AND NOT EXISTS (SELECT 1 FROM accounting.bank_match_removal r WHERE r.match_id = m.id)
    ) THEN
        RAISE EXCEPTION 'cash line is already matched'
            USING ERRCODE = 'unique_violation', CONSTRAINT = 'bank_match_ledger_line_live';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER bank_match_ledger_line_live
    BEFORE INSERT ON accounting.bank_match
    FOR EACH ROW EXECUTE FUNCTION accounting.guard_live_bank_match();
ALTER FUNCTION accounting.guard_live_bank_match() OWNER TO civiclevy_owner;
GRANT EXECUTE ON FUNCTION accounting.guard_live_bank_match() TO civiclevy_accounting_runtime;

-- +goose Down
DROP TRIGGER bank_match_ledger_line_live ON accounting.bank_match;
DROP FUNCTION accounting.guard_live_bank_match();
DROP TABLE accounting.bank_match_removal;
ALTER TABLE accounting.bank_match
    ADD CONSTRAINT bank_match_statement_line_key UNIQUE (statement_line_id),
    ADD CONSTRAINT bank_match_ledger_line_key UNIQUE (ledger_line_id);
REVOKE UPDATE (state, revision, explained_reason, explained_by)
    ON accounting.bank_statement_line FROM civiclevy_accounting_runtime;
ALTER TABLE accounting.bank_statement_line
    DROP CONSTRAINT bank_statement_line_explained_actor,
    DROP CONSTRAINT bank_statement_line_explained_pair,
    DROP CONSTRAINT bank_statement_line_explained_by_blank,
    DROP CONSTRAINT bank_statement_line_explained_reason_blank,
    DROP CONSTRAINT bank_statement_line_state_check,
    DROP COLUMN explained_by,
    DROP COLUMN explained_reason,
    ALTER COLUMN state SET DEFAULT 'unmatched';
UPDATE accounting.bank_statement_line SET state = 'unmatched' WHERE state <> 'unmatched';
ALTER TABLE accounting.bank_statement_line
    ADD CONSTRAINT bank_statement_line_state_check CHECK (state IN ('unmatched'));
