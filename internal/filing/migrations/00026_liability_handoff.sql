-- +goose Up
-- One liability handoff to Accounting and its ordered posting entries.
-- A handoff carries stable business references so redelivery applies each
-- entry once. Entries are append-only and unique by business reference.
CREATE TABLE filing.liability_handoff (
    reference              text        PRIMARY KEY CHECK (length(reference) > 0),
    "return"               text        NOT NULL REFERENCES filing.tax_return(reference),
    registration_reference text        NOT NULL CHECK (length(registration_reference) > 0),
    cause                  text        NOT NULL CHECK (cause IN
                              ('first_posting', 'supersede', 'cancel', 'restore',
                               'deemed_replacement')),
    state                  text        NOT NULL DEFAULT 'requested'
                              CHECK (state IN ('requested', 'acknowledged', 'refused')),
    refusal_reason         text        NOT NULL DEFAULT '',
    attempts               integer     NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    journal_reference      text        NOT NULL DEFAULT '',
    revision               integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    CONSTRAINT liability_handoff_refusal_check
        CHECK (state <> 'refused' OR length(refusal_reason) > 0)
);
ALTER TABLE filing.liability_handoff OWNER TO civiclevy_owner;

CREATE INDEX liability_handoff_return_idx
    ON filing.liability_handoff ("return", cause);

REVOKE ALL ON filing.liability_handoff FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE ON filing.liability_handoff TO civiclevy_filing_runtime;

CREATE TABLE filing.liability_handoff_entry (
    handoff            text        NOT NULL REFERENCES filing.liability_handoff(reference),
    sequence           integer     NOT NULL CHECK (sequence >= 1),
    kind               text        NOT NULL CHECK (kind IN ('post', 'reverse')),
    business_reference text        NOT NULL UNIQUE CHECK (length(business_reference) > 0),
    version_no         integer     NOT NULL CHECK (version_no >= 1),
    amount             bigint      NOT NULL,
    currency           text        NOT NULL CHECK (length(currency) > 0),
    reverses           text        NOT NULL DEFAULT '',
    PRIMARY KEY (handoff, sequence),
    CONSTRAINT liability_handoff_entry_reverses_check CHECK (
        (kind = 'post' AND length(reverses) = 0)
        OR (kind = 'reverse' AND length(reverses) > 0)
    )
);
ALTER TABLE filing.liability_handoff_entry OWNER TO civiclevy_owner;

CREATE UNIQUE INDEX liability_handoff_entry_reverses_key
    ON filing.liability_handoff_entry (reverses)
    WHERE kind = 'reverse';

REVOKE ALL ON filing.liability_handoff_entry FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.liability_handoff_entry TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE FUNCTION filing.liability_handoff_entry_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'liability_handoff_entry is append-only';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.liability_handoff_entry_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.liability_handoff_entry_append_only()
    FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER liability_handoff_entry_no_mutation
    BEFORE UPDATE OR DELETE ON filing.liability_handoff_entry
    FOR EACH ROW EXECUTE FUNCTION filing.liability_handoff_entry_append_only();

-- A reverse entry must name a posting of the same return and version so a
-- ledger reversal can never target another account or another liability.
-- +goose StatementBegin
CREATE FUNCTION filing.liability_handoff_entry_reverse_check() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF NEW.kind <> 'reverse' THEN
        RETURN NEW;
    END IF;
    IF NOT EXISTS (
        SELECT 1
        FROM filing.liability_handoff_entry e
        JOIN filing.liability_handoff target ON target.reference = e.handoff
        JOIN filing.liability_handoff source ON source.reference = NEW.handoff
        WHERE e.business_reference = NEW.reverses
          AND e.kind = 'post'
          AND e.version_no = NEW.version_no
          AND target."return" = source."return"
    ) THEN
        RAISE EXCEPTION 'liability_handoff_entry reverse must name a posting of the same return and version'
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.liability_handoff_entry_reverse_check() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.liability_handoff_entry_reverse_check()
    FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER liability_handoff_entry_reverse_valid
    BEFORE INSERT ON filing.liability_handoff_entry
    FOR EACH ROW EXECUTE FUNCTION filing.liability_handoff_entry_reverse_check();

-- Append-only record of which return version stands. A null version_no
-- records that nothing stands after a cancellation.
CREATE TABLE filing.return_standing (
    "return"   text    NOT NULL REFERENCES filing.tax_return(reference),
    sequence   integer NOT NULL CHECK (sequence >= 1),
    version_no integer CHECK (version_no IS NULL OR version_no >= 1),
    cause      text    NOT NULL CHECK (cause IN ('first', 'supersede', 'cancel', 'restore')),
    handoff    text    NOT NULL REFERENCES filing.liability_handoff(reference),
    PRIMARY KEY ("return", sequence),
    CONSTRAINT return_standing_version_key FOREIGN KEY ("return", version_no)
        REFERENCES filing.return_version ("return", version_no)
);
ALTER TABLE filing.return_standing OWNER TO civiclevy_owner;

REVOKE ALL ON filing.return_standing FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.return_standing TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE FUNCTION filing.return_standing_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'return_standing is append-only';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.return_standing_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.return_standing_append_only()
    FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER return_standing_no_mutation
    BEFORE UPDATE OR DELETE ON filing.return_standing
    FOR EACH ROW EXECUTE FUNCTION filing.return_standing_append_only();

-- +goose Down
DROP TRIGGER return_standing_no_mutation ON filing.return_standing;
DROP FUNCTION filing.return_standing_append_only();
DROP TABLE filing.return_standing;
DROP TRIGGER liability_handoff_entry_reverse_valid ON filing.liability_handoff_entry;
DROP FUNCTION filing.liability_handoff_entry_reverse_check();
DROP TRIGGER liability_handoff_entry_no_mutation ON filing.liability_handoff_entry;
DROP FUNCTION filing.liability_handoff_entry_append_only();
DROP INDEX filing.liability_handoff_entry_reverses_key;
DROP TABLE filing.liability_handoff_entry;
DROP INDEX filing.liability_handoff_return_idx;
DROP TABLE filing.liability_handoff;
