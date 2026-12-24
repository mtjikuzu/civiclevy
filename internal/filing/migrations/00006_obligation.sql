-- +goose Up
-- Filing's own derived obligations and their append-only state history. One
-- obligation exists per registration, return type and period start.
CREATE TABLE filing.obligation (
    reference              text        PRIMARY KEY CHECK (length(reference) > 0),
    registration_reference text        NOT NULL CHECK (length(registration_reference) > 0),
    return_type            text        NOT NULL CHECK (length(return_type) > 0),
    period_start           text        NOT NULL CHECK (length(period_start) > 0),
    period_end             text        NOT NULL CHECK (length(period_end) > 0),
    opens_on               text        NOT NULL CHECK (length(opens_on) > 0),
    statutory_due_date     text        NOT NULL CHECK (length(statutory_due_date) > 0),
    effective_due_date     text        NOT NULL CHECK (length(effective_due_date) > 0),
    extended_due_date      text        NOT NULL DEFAULT '',
    state                  text        NOT NULL DEFAULT 'scheduled' CHECK (state IN
                              ('scheduled', 'open', 'overdue', 'escalated', 'filed', 'cancelled', 'waived')),
    cancel_reason          text        NOT NULL DEFAULT '',
    final_period           boolean     NOT NULL DEFAULT false,
    original_period_end    text        NOT NULL DEFAULT '',
    filed_return           text        NOT NULL DEFAULT '',
    first_filed_on         text        NOT NULL DEFAULT '',
    escalated_on           text        NOT NULL DEFAULT '',
    review_flag            boolean     NOT NULL DEFAULT false,
    revision               integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    CONSTRAINT obligation_registration_return_period_key
        UNIQUE (registration_reference, return_type, period_start),
    CONSTRAINT obligation_period_order_check CHECK (period_end > period_start)
);
ALTER TABLE filing.obligation OWNER TO civiclevy_owner;

CREATE INDEX obligation_registration_due_idx
    ON filing.obligation (registration_reference, effective_due_date, period_start);

REVOKE ALL ON filing.obligation FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.obligation TO civiclevy_filing_runtime;

-- Every obligation move writes its history row in the same transaction. Rows
-- are never updated or deleted.
CREATE TABLE filing.obligation_history (
    id           bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    obligation   text        NOT NULL REFERENCES filing.obligation(reference),
    sequence     integer     NOT NULL CHECK (sequence >= 1),
    from_state   text        NOT NULL DEFAULT '',
    to_state     text        NOT NULL CHECK (to_state IN
                     ('scheduled', 'open', 'overdue', 'escalated', 'filed', 'cancelled', 'waived')),
    cause        text        NOT NULL CHECK (length(cause) > 0),
    source_event text        NOT NULL DEFAULT '',
    actor        text        NOT NULL DEFAULT '',
    recorded_at  timestamptz NOT NULL,
    CONSTRAINT obligation_history_sequence_key UNIQUE (obligation, sequence)
);
ALTER TABLE filing.obligation_history OWNER TO civiclevy_owner;
ALTER SEQUENCE filing.obligation_history_id_seq OWNER TO civiclevy_owner;

REVOKE ALL ON filing.obligation_history FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
REVOKE ALL ON SEQUENCE filing.obligation_history_id_seq FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.obligation_history TO civiclevy_filing_runtime;
GRANT USAGE, SELECT ON SEQUENCE filing.obligation_history_id_seq TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE FUNCTION filing.obligation_history_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'obligation_history is append-only';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.obligation_history_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.obligation_history_append_only() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER obligation_history_no_mutation
    BEFORE UPDATE OR DELETE ON filing.obligation_history
    FOR EACH ROW EXECUTE FUNCTION filing.obligation_history_append_only();

-- +goose Down
DROP TRIGGER obligation_history_no_mutation ON filing.obligation_history;
DROP FUNCTION filing.obligation_history_append_only();
DROP TABLE filing.obligation_history;
DROP INDEX obligation_registration_due_idx;
DROP TABLE filing.obligation;
