-- +goose Up
ALTER TABLE party ADD COLUMN first_import_intent_on date;

CREATE TABLE risk_assessment (
    id                   bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    subject              text        NOT NULL REFERENCES party(reference),
    revision             integer     NOT NULL CHECK (revision >= 1),
    application          text        NOT NULL DEFAULT '',
    application_revision integer     NOT NULL DEFAULT 0 CHECK (application_revision >= 0),
    pack_version         text        NOT NULL CHECK (length(pack_version) > 0),
    band                 text        NOT NULL CHECK (band IN ('standard', 'review')),
    rule_id              text        NOT NULL CHECK (length(rule_id) > 0),
    reasons              text[]      NOT NULL DEFAULT '{}',
    assessed_at          timestamptz NOT NULL,
    CONSTRAINT risk_assessment_revision_key UNIQUE (subject, revision),
    CONSTRAINT risk_assessment_reasons_check CHECK (
        (band = 'standard' AND cardinality(reasons) = 0)
        OR (band = 'review' AND cardinality(reasons) > 0)
    )
);

CREATE INDEX risk_assessment_subject_idx
    ON risk_assessment (subject, revision DESC, id DESC);

-- +goose StatementBegin
CREATE FUNCTION reject_risk_assessment_mutation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'risk_assessment is append-only';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER risk_assessment_no_mutation
    BEFORE UPDATE OR DELETE ON risk_assessment
    FOR EACH ROW
    EXECUTE FUNCTION reject_risk_assessment_mutation();

-- +goose Down
DROP TRIGGER IF EXISTS risk_assessment_no_mutation ON risk_assessment;
DROP FUNCTION IF EXISTS reject_risk_assessment_mutation();
DROP INDEX risk_assessment_subject_idx;
DROP TABLE risk_assessment;
ALTER TABLE party DROP COLUMN first_import_intent_on;
