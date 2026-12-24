-- +goose Up
-- Accounting owns an append-only journal keyed by source, kind and business
-- reference. Identical retries reuse the original acknowledgement; changed
-- content under the same reference is refused and never rewrites a row.
CREATE TABLE accounting.journal (
    id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    source           text        NOT NULL CHECK (length(source) > 0),
    kind             text        NOT NULL CHECK (kind ~ '^(post|reverse)$'),
    business_reference text      NOT NULL CHECK (length(business_reference) > 0),
    handoff_reference text       NOT NULL CHECK (length(handoff_reference) > 0),
    return_reference text        NOT NULL CHECK (length(return_reference) > 0),
    version_no       integer     NOT NULL CHECK (version_no >= 1),
    amount           text        NOT NULL CHECK (amount ~ '^-?[0-9]{1,14}(\.[0-9]{1,9})?$'),
    currency         text        NOT NULL CHECK (length(currency) > 0),
    reverses         text        NOT NULL DEFAULT '' CHECK (reverses <> business_reference),
    recorded_at      timestamptz NOT NULL,
    CONSTRAINT journal_business_key UNIQUE (source, kind, business_reference),
    CONSTRAINT journal_reverse_target_check CHECK (
        (kind = 'post' AND reverses = '')
        OR (kind = 'reverse' AND length(reverses) > 0)
    )
);

-- One post entry can be reversed at most once.
CREATE UNIQUE INDEX journal_reversed_once_idx
    ON accounting.journal (source, reverses)
    WHERE kind = 'reverse';

CREATE INDEX journal_handoff_idx
    ON accounting.journal (handoff_reference, id);

CREATE TABLE accounting.handoff_acknowledgement (
    handoff_reference  text        PRIMARY KEY CHECK (length(handoff_reference) > 0),
    source             text        NOT NULL CHECK (length(source) > 0),
    request_digest     text        NOT NULL CHECK (length(request_digest) = 64),
    business_references jsonb      NOT NULL,
    journal_reference  text        NOT NULL UNIQUE CHECK (length(journal_reference) > 0),
    acknowledged_at    timestamptz NOT NULL
);

CREATE SEQUENCE accounting.journal_reference_seq;

-- +goose StatementBegin
CREATE FUNCTION accounting.reject_journal_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'accounting journal is append-only';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER journal_append_only
    BEFORE UPDATE OR DELETE ON accounting.journal
    FOR EACH ROW EXECUTE FUNCTION accounting.reject_journal_mutation();

CREATE TRIGGER handoff_acknowledgement_append_only
    BEFORE UPDATE OR DELETE ON accounting.handoff_acknowledgement
    FOR EACH ROW EXECUTE FUNCTION accounting.reject_journal_mutation();

ALTER TABLE accounting.journal OWNER TO civiclevy_owner;
ALTER TABLE accounting.handoff_acknowledgement OWNER TO civiclevy_owner;
ALTER SEQUENCE accounting.journal_reference_seq OWNER TO civiclevy_owner;
ALTER FUNCTION accounting.reject_journal_mutation() OWNER TO civiclevy_owner;

REVOKE ALL ON accounting.journal, accounting.handoff_acknowledgement FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
REVOKE ALL ON SEQUENCE accounting.journal_reference_seq FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
REVOKE ALL ON FUNCTION accounting.reject_journal_mutation() FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;

GRANT SELECT, INSERT, UPDATE, DELETE ON accounting.journal, accounting.handoff_acknowledgement TO civiclevy_accounting_runtime;
GRANT USAGE ON SEQUENCE accounting.journal_reference_seq TO civiclevy_accounting_runtime;
GRANT EXECUTE ON FUNCTION accounting.reject_journal_mutation() TO civiclevy_accounting_runtime;

-- Updates and deletes are refused both by privilege and by trigger.
REVOKE UPDATE, DELETE, TRUNCATE ON accounting.journal, accounting.handoff_acknowledgement FROM civiclevy_accounting_runtime;

-- +goose Down
DROP TRIGGER handoff_acknowledgement_append_only ON accounting.handoff_acknowledgement;
DROP TRIGGER journal_append_only ON accounting.journal;
DROP FUNCTION accounting.reject_journal_mutation();
DROP SEQUENCE accounting.journal_reference_seq;
DROP TABLE accounting.handoff_acknowledgement;
DROP TABLE accounting.journal;
