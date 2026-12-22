-- +goose Up
ALTER TABLE review_candidate ADD COLUMN resolution_signature text NOT NULL DEFAULT '';
-- Retain historical decisions without manufacturing signatures for them.
ALTER TABLE review_candidate ADD CONSTRAINT signed_resolution CHECK (
    (resolution = 'open' AND length(resolution_signature) = 0) OR
    (resolution <> 'open' AND length(resolution_signature) = 128 AND length(btrim(resolution_reason)) > 0)
) NOT VALID;

-- +goose StatementBegin
CREATE FUNCTION enforce_duplicate_independence() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT FROM review_candidate
               WHERE application = NEW.target AND revision = NEW.target_revision
                 AND resolution = 'confirmed' AND reviewer = NEW.actor) THEN
        RAISE EXCEPTION 'duplicate disposition requires independent review' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER independent_duplicate_decision BEFORE INSERT ON registration_decision
    FOR EACH ROW WHEN (NEW.action IN ('approved', 'rejected'))
    EXECUTE FUNCTION enforce_duplicate_independence();

CREATE TABLE duplicate_application_link (
    application text NOT NULL REFERENCES party_application(reference),
    revision integer NOT NULL,
    candidate_reference text NOT NULL,
    taxpayer text NOT NULL REFERENCES taxpayer(reference),
    controller text NOT NULL,
    approved_by text NOT NULL CHECK (approved_by <> controller),
    reason text NOT NULL CHECK (length(btrim(reason)) > 0),
    approved_at timestamptz NOT NULL,
    PRIMARY KEY (application, revision),
    FOREIGN KEY (application, revision, candidate_reference)
        REFERENCES review_candidate(application, revision, candidate_reference)
);
CREATE TRIGGER immutable_duplicate_link BEFORE UPDATE OR DELETE ON duplicate_application_link
    FOR EACH ROW EXECUTE FUNCTION reject_history_record_mutation();

-- +goose Down
DROP TABLE duplicate_application_link;
DROP TRIGGER independent_duplicate_decision ON registration_decision;
DROP FUNCTION enforce_duplicate_independence();
ALTER TABLE review_candidate DROP COLUMN resolution_signature;
