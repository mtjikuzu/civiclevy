-- +goose Up
-- One immutable post-filing finding per accepted return version and rule.
-- A finding never blocks or changes the return; visibility decides whether
-- the taxpayer sees it or only officers do.
CREATE TABLE filing.post_filing_finding (
    "return"     text    NOT NULL,
    version_no   integer NOT NULL CHECK (version_no >= 1),
    rule         text    NOT NULL CHECK (length(rule) > 0),
    reason       text    NOT NULL CHECK (length(reason) > 0),
    visibility   text    NOT NULL CHECK (visibility IN ('taxpayer', 'officer')),
    detail       text    NOT NULL DEFAULT '',
    PRIMARY KEY ("return", version_no, rule),
    CONSTRAINT post_filing_finding_version_key FOREIGN KEY ("return", version_no)
        REFERENCES filing.return_version ("return", version_no)
);
ALTER TABLE filing.post_filing_finding OWNER TO civiclevy_owner;

REVOKE ALL ON filing.post_filing_finding FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.post_filing_finding TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE FUNCTION filing.post_filing_finding_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'post_filing_finding is append-only';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.post_filing_finding_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.post_filing_finding_append_only() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER post_filing_finding_no_mutation
    BEFORE UPDATE OR DELETE ON filing.post_filing_finding
    FOR EACH ROW EXECUTE FUNCTION filing.post_filing_finding_append_only();

-- +goose Down
DROP TRIGGER post_filing_finding_no_mutation ON filing.post_filing_finding;
DROP FUNCTION filing.post_filing_finding_append_only();
DROP TABLE filing.post_filing_finding;
