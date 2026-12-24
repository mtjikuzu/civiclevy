-- +goose Up
-- One immutable submitted return version per return and dense version
-- number. Content, digest, filing instant and submission facts never change;
-- only the processing state and revision may move. The partial unique index
-- allows at most one version of a return to be active in processing.
CREATE TABLE filing.return_version (
    "return"              text        NOT NULL REFERENCES filing.tax_return(reference),
    version_no            integer     NOT NULL CHECK (version_no >= 1),
    kind                  text        NOT NULL DEFAULT 'original' CHECK (kind IN
                              ('original', 'taxpayer_amendment', 'officer_revision',
                               'auto_correction', 'deemed', 'copy')),
    prior_version         integer     NOT NULL DEFAULT 0 CHECK (prior_version >= 0),
    state                 text        NOT NULL DEFAULT 'submitted' CHECK (state IN
                              ('submitted', 'awaiting_prior', 'awaiting_approval', 'assessed',
                               'handed_over', 'posted', 'rejected', 'replaced', 'withdrawn')),
    channel               text        NOT NULL CHECK (length(channel) > 0),
    definition_code       text        NOT NULL CHECK (length(definition_code) > 0),
    definition_version    integer     NOT NULL CHECK (definition_version >= 1),
    content               jsonb       NOT NULL CHECK (jsonb_typeof(content) = 'object'),
    content_digest        text        NOT NULL CHECK (content_digest ~ '^[0-9a-f]{64}$'),
    nil                   boolean     NOT NULL DEFAULT false,
    reason                text        NOT NULL DEFAULT '',
    acknowledged_warnings jsonb       NOT NULL DEFAULT '[]'::jsonb
                                      CHECK (jsonb_typeof(acknowledged_warnings) = 'array'),
    submitted_by          text        NOT NULL CHECK (length(submitted_by) > 0),
    on_behalf_of          text        NOT NULL DEFAULT '',
    filed_at              timestamptz NOT NULL,
    filed_on              text        NOT NULL CHECK (filed_on ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'),
    revision              integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    PRIMARY KEY ("return", version_no),
    CONSTRAINT return_version_prior_check CHECK (prior_version < version_no)
);
ALTER TABLE filing.return_version OWNER TO civiclevy_owner;

CREATE UNIQUE INDEX return_version_in_flight_key
    ON filing.return_version ("return")
    WHERE state IN ('submitted', 'awaiting_approval', 'assessed', 'handed_over');

REVOKE ALL ON filing.return_version FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.return_version TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE FUNCTION filing.return_version_immutable() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'return_version rows cannot be deleted';
    END IF;
    IF NEW."return" IS DISTINCT FROM OLD."return"
       OR NEW.version_no IS DISTINCT FROM OLD.version_no
       OR NEW.kind IS DISTINCT FROM OLD.kind
       OR NEW.prior_version IS DISTINCT FROM OLD.prior_version
       OR NEW.channel IS DISTINCT FROM OLD.channel
       OR NEW.definition_code IS DISTINCT FROM OLD.definition_code
       OR NEW.definition_version IS DISTINCT FROM OLD.definition_version
       OR NEW.content IS DISTINCT FROM OLD.content
       OR NEW.content_digest IS DISTINCT FROM OLD.content_digest
       OR NEW.nil IS DISTINCT FROM OLD.nil
       OR NEW.reason IS DISTINCT FROM OLD.reason
       OR NEW.acknowledged_warnings IS DISTINCT FROM OLD.acknowledged_warnings
       OR NEW.submitted_by IS DISTINCT FROM OLD.submitted_by
       OR NEW.on_behalf_of IS DISTINCT FROM OLD.on_behalf_of
       OR NEW.filed_at IS DISTINCT FROM OLD.filed_at
       OR NEW.filed_on IS DISTINCT FROM OLD.filed_on THEN
        RAISE EXCEPTION 'return_version content and filing facts are immutable';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.return_version_immutable() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.return_version_immutable() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER return_version_no_mutation
    BEFORE UPDATE OR DELETE ON filing.return_version
    FOR EACH ROW EXECUTE FUNCTION filing.return_version_immutable();

-- Append-only state history of every return version.
CREATE TABLE filing.return_version_history (
    id          bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    "return"    text        NOT NULL,
    version_no  integer     NOT NULL CHECK (version_no >= 1),
    sequence    integer     NOT NULL CHECK (sequence >= 1),
    from_state  text        NOT NULL DEFAULT '',
    to_state    text        NOT NULL CHECK (to_state IN
                    ('submitted', 'awaiting_prior', 'awaiting_approval', 'assessed',
                     'handed_over', 'posted', 'rejected', 'replaced', 'withdrawn')),
    cause       text        NOT NULL CHECK (length(cause) > 0),
    actor       text        NOT NULL DEFAULT '',
    recorded_at timestamptz NOT NULL,
    CONSTRAINT return_version_history_version_key
        FOREIGN KEY ("return", version_no)
        REFERENCES filing.return_version ("return", version_no),
    CONSTRAINT return_version_history_sequence_key
        UNIQUE ("return", version_no, sequence)
);
ALTER TABLE filing.return_version_history OWNER TO civiclevy_owner;
ALTER SEQUENCE filing.return_version_history_id_seq OWNER TO civiclevy_owner;

REVOKE ALL ON filing.return_version_history FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
REVOKE ALL ON SEQUENCE filing.return_version_history_id_seq FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.return_version_history TO civiclevy_filing_runtime;
GRANT USAGE, SELECT ON SEQUENCE filing.return_version_history_id_seq TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE FUNCTION filing.return_version_history_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'return_version_history is append-only';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.return_version_history_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.return_version_history_append_only() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER return_version_history_no_mutation
    BEFORE UPDATE OR DELETE ON filing.return_version_history
    FOR EACH ROW EXECUTE FUNCTION filing.return_version_history_append_only();

-- +goose Down
DROP TRIGGER return_version_history_no_mutation ON filing.return_version_history;
DROP FUNCTION filing.return_version_history_append_only();
DROP TABLE filing.return_version_history;
DROP TRIGGER return_version_no_mutation ON filing.return_version;
DROP FUNCTION filing.return_version_immutable();
DROP INDEX return_version_in_flight_key;
DROP TABLE filing.return_version;
