-- +goose Up
ALTER TABLE type_backdate_authority
    DROP CONSTRAINT type_backdate_authority_application_revision_evidence_fkey,
    ADD COLUMN evidence_version integer NOT NULL DEFAULT 1;

ALTER TABLE application_evidence
    DROP CONSTRAINT application_evidence_pkey,
    ADD COLUMN version integer NOT NULL DEFAULT 1 CHECK (version > 0),
    ADD COLUMN review_state text NOT NULL DEFAULT 'attached'
        CHECK (review_state IN ('attached','verified','rejected','superseded')),
    ADD COLUMN reviewed_by text,
    ADD COLUMN rejection_reason text NOT NULL DEFAULT '',
    ADD COLUMN paper_received_at timestamptz,
    ADD PRIMARY KEY (application, revision, reference, version),
    ADD CHECK (review_state NOT IN ('verified','rejected') OR (reviewed_by IS NOT NULL AND scan='clean')),
    ADD CHECK (review_state <> 'rejected' OR btrim(rejection_reason) <> '');

ALTER TABLE type_backdate_authority ADD CONSTRAINT backdate_evidence_version
    FOREIGN KEY (application,revision,evidence,evidence_version)
    REFERENCES application_evidence(application,revision,reference,version);

CREATE UNIQUE INDEX current_application_evidence ON application_evidence(application,revision,reference)
    WHERE review_state <> 'superseded';

CREATE TRIGGER retain_application_evidence BEFORE DELETE ON application_evidence
    FOR EACH ROW EXECUTE FUNCTION reject_history_record_mutation();

-- +goose StatementBegin
CREATE FUNCTION independent_evidence_review() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM party_application_contributor
               WHERE application=NEW.application AND principal=NEW.reviewed_by) THEN
        RAISE EXCEPTION 'evidence reviewer contributed to application';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER check_evidence_reviewer BEFORE INSERT OR UPDATE OF reviewed_by ON application_evidence
    FOR EACH ROW WHEN (NEW.reviewed_by IS NOT NULL) EXECUTE FUNCTION independent_evidence_review();

-- +goose Down
ALTER TABLE type_backdate_authority DROP CONSTRAINT backdate_evidence_version, DROP COLUMN evidence_version;
-- Refuse a downgrade that would discard historical versions.
DROP TRIGGER check_evidence_reviewer ON application_evidence;
DROP FUNCTION independent_evidence_review();
DROP TRIGGER retain_application_evidence ON application_evidence;
DROP INDEX current_application_evidence;
ALTER TABLE application_evidence DROP CONSTRAINT application_evidence_pkey,
    DROP COLUMN paper_received_at, DROP COLUMN rejection_reason, DROP COLUMN reviewed_by,
    DROP COLUMN review_state, DROP COLUMN version,
    ADD PRIMARY KEY (application, revision, reference);
ALTER TABLE type_backdate_authority ADD FOREIGN KEY (application,revision,evidence)
    REFERENCES application_evidence(application,revision,reference);
