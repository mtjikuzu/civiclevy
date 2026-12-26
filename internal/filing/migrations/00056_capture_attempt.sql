-- +goose Up
-- One independent keying pass of a paper document. Passes are numbered from 1
-- and are append-only: an officer cannot key the same document twice, and a
-- saved pass is never rewritten or deleted.
CREATE TABLE filing.capture_attempt (
    document     text        NOT NULL REFERENCES filing.paper_document(reference),
    pass_no      integer     NOT NULL CHECK (pass_no >= 1),
    officer      text        NOT NULL CHECK (length(officer) > 0),
    content      jsonb       NOT NULL DEFAULT '{}'::jsonb
                             CHECK (jsonb_typeof(content) = 'object'),
    completed_at timestamptz NOT NULL,
    PRIMARY KEY (document, pass_no)
);
ALTER TABLE filing.capture_attempt OWNER TO civiclevy_owner;

CREATE UNIQUE INDEX capture_attempt_document_officer_key
    ON filing.capture_attempt (document, officer);

REVOKE ALL ON filing.capture_attempt FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.capture_attempt TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE FUNCTION filing.capture_attempt_distinct_officers() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM filing.capture_attempt a
        WHERE a.document = NEW.document AND a.officer = NEW.officer
          AND a.pass_no <> NEW.pass_no
    ) THEN
        RAISE EXCEPTION 'capture passes of a document must be keyed by different officers';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.capture_attempt_distinct_officers() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.capture_attempt_distinct_officers()
    FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER capture_attempt_distinct_officers
    BEFORE INSERT ON filing.capture_attempt
    FOR EACH ROW EXECUTE FUNCTION filing.capture_attempt_distinct_officers();

-- +goose StatementBegin
CREATE FUNCTION filing.capture_attempt_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'capture_attempt is append-only';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.capture_attempt_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.capture_attempt_append_only()
    FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER capture_attempt_no_mutation
    BEFORE UPDATE OR DELETE ON filing.capture_attempt
    FOR EACH ROW EXECUTE FUNCTION filing.capture_attempt_append_only();

-- +goose Down
DROP TRIGGER capture_attempt_no_mutation ON filing.capture_attempt;
DROP FUNCTION filing.capture_attempt_append_only();
DROP TRIGGER capture_attempt_distinct_officers ON filing.capture_attempt;
DROP FUNCTION filing.capture_attempt_distinct_officers();
DROP INDEX filing.capture_attempt_document_officer_key;
DROP TABLE filing.capture_attempt;
