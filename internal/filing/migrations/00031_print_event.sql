-- +goose Up
-- One append-only audit row per print of a Filing document, keyed by the
-- subject reference and the print number. The first print is the original;
-- later prints are copies numbered by print_no. A reprint never mutates the
-- receipt, document or obligation it prints.
CREATE TABLE filing.print_event (
    subject    text        NOT NULL CHECK (length(subject) > 0),
    print_no   integer     NOT NULL CHECK (print_no >= 1),
    printed_by text        NOT NULL CHECK (length(printed_by) > 0),
    printed_at timestamptz NOT NULL,
    PRIMARY KEY (subject, print_no)
);
ALTER TABLE filing.print_event OWNER TO civiclevy_owner;

CREATE INDEX print_event_subject_idx
    ON filing.print_event (subject, printed_at);

REVOKE ALL ON filing.print_event FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.print_event TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE FUNCTION filing.print_event_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'print_event is append-only';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.print_event_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.print_event_append_only() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER print_event_no_mutation
    BEFORE UPDATE OR DELETE ON filing.print_event
    FOR EACH ROW EXECUTE FUNCTION filing.print_event_append_only();

-- +goose Down
DROP TRIGGER print_event_no_mutation ON filing.print_event;
DROP FUNCTION filing.print_event_append_only();
DROP INDEX filing.print_event_subject_idx;
DROP TABLE filing.print_event;
