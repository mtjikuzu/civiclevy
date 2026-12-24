-- +goose Up
-- The shared Filing request header and its append-only state history. Every
-- maker-checker decision uses one request row; the first kind is extension.
-- A partial unique index allows one open request per kind and subject.
CREATE TABLE filing.request (
    reference         text        PRIMARY KEY CHECK (length(reference) > 0),
    kind              text        NOT NULL CHECK (length(kind) > 0),
    subject_kind      text        NOT NULL CHECK (length(subject_kind) > 0),
    subject_reference text        NOT NULL CHECK (length(subject_reference) > 0),
    subject_revision  integer     NOT NULL CHECK (subject_revision >= 1),
    state             text        NOT NULL DEFAULT 'proposed' CHECK (state IN
                          ('draft', 'proposed', 'approved', 'rejected', 'sent_back',
                           'withdrawn', 'auto_rejected')),
    proposed_by       text        NOT NULL CHECK (length(proposed_by) > 0),
    office            text        NOT NULL DEFAULT '',
    payload           jsonb       NOT NULL DEFAULT '{}'::jsonb
                          CHECK (jsonb_typeof(payload) = 'object'),
    schedule          jsonb       NOT NULL DEFAULT '{}'::jsonb
                          CHECK (jsonb_typeof(schedule) = 'object'),
    reason            text        NOT NULL DEFAULT '',
    revision          integer     NOT NULL DEFAULT 1 CHECK (revision >= 1)
);
ALTER TABLE filing.request OWNER TO civiclevy_owner;

CREATE UNIQUE INDEX request_open_subject_key
    ON filing.request (kind, subject_kind, subject_reference)
    WHERE state IN ('draft', 'proposed', 'sent_back');
CREATE INDEX request_subject_idx
    ON filing.request (kind, subject_kind, subject_reference, state);

REVOKE ALL ON filing.request FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.request TO civiclevy_filing_runtime;

CREATE TABLE filing.request_history (
    id          bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    request     text        NOT NULL REFERENCES filing.request(reference),
    sequence    integer     NOT NULL CHECK (sequence >= 1),
    from_state  text        NOT NULL DEFAULT '',
    to_state    text        NOT NULL CHECK (to_state IN
                    ('draft', 'proposed', 'approved', 'rejected', 'sent_back',
                     'withdrawn', 'auto_rejected')),
    cause       text        NOT NULL CHECK (length(cause) > 0),
    actor       text        NOT NULL DEFAULT '',
    recorded_at timestamptz NOT NULL,
    CONSTRAINT request_history_sequence_key UNIQUE (request, sequence)
);
ALTER TABLE filing.request_history OWNER TO civiclevy_owner;
ALTER SEQUENCE filing.request_history_id_seq OWNER TO civiclevy_owner;

REVOKE ALL ON filing.request_history FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
REVOKE ALL ON SEQUENCE filing.request_history_id_seq FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.request_history TO civiclevy_filing_runtime;
GRANT USAGE, SELECT ON SEQUENCE filing.request_history_id_seq TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE FUNCTION filing.request_history_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'request_history is append-only';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.request_history_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.request_history_append_only() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER request_history_no_mutation
    BEFORE UPDATE OR DELETE ON filing.request_history
    FOR EACH ROW EXECUTE FUNCTION filing.request_history_append_only();

-- +goose Down
DROP TRIGGER request_history_no_mutation ON filing.request_history;
DROP FUNCTION filing.request_history_append_only();
DROP TABLE filing.request_history;
DROP INDEX request_subject_idx;
DROP INDEX request_open_subject_key;
DROP TABLE filing.request;
