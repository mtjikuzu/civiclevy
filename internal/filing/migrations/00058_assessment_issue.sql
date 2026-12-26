-- +goose Up
-- Preserve the order of the blocking issues returned by the pinned validator.
CREATE TABLE filing.assessment_issue (
    "return"   text    NOT NULL,
    version_no integer NOT NULL,
    sequence   integer NOT NULL CHECK (sequence > 0),
    rule       text    NOT NULL CHECK (rule <> ''),
    pointer    text    NOT NULL CHECK (pointer <> ''),
    reason     text    NOT NULL CHECK (reason <> ''),
    PRIMARY KEY ("return", version_no, sequence),
    FOREIGN KEY ("return", version_no) REFERENCES filing.assessment ("return", version_no)
);
ALTER TABLE filing.assessment_issue OWNER TO civiclevy_owner;
REVOKE ALL ON filing.assessment_issue FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.assessment_issue TO civiclevy_filing_runtime;
CREATE TRIGGER assessment_issue_no_mutation
    BEFORE UPDATE OR DELETE ON filing.assessment_issue
    FOR EACH ROW EXECUTE FUNCTION filing.assessment_immutable();

-- +goose Down
DROP TABLE filing.assessment_issue;
