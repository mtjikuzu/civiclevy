-- +goose Up
CREATE TABLE submission_evidence_catalogue (
    target text NOT NULL,
    revision integer NOT NULL CHECK (revision > 0),
    version text NOT NULL CHECK (length(version) > 0),
    requirements jsonb NOT NULL CHECK (jsonb_typeof(requirements) = 'array'),
    PRIMARY KEY (target, revision)
);
CREATE TRIGGER immutable_submission_evidence_catalogue
    BEFORE UPDATE OR DELETE ON submission_evidence_catalogue
    FOR EACH ROW EXECUTE FUNCTION reject_history_record_mutation();

-- +goose Down
DROP TABLE submission_evidence_catalogue;
