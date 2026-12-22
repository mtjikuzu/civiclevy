-- +goose Up
CREATE TABLE verification_review (
    application text NOT NULL,
    revision integer NOT NULL,
    provider text NOT NULL,
    cycle integer NOT NULL,
    attempt integer NOT NULL,
    outcome text NOT NULL CHECK (outcome IN ('passed', 'failed')),
    decided_by text NOT NULL CHECK (length(btrim(decided_by)) > 0),
    reason text NOT NULL CHECK (length(btrim(reason)) > 0),
    sealed_evidence bytea NOT NULL CHECK (octet_length(sealed_evidence) > 0),
    decided_at timestamptz NOT NULL,
    PRIMARY KEY (application, revision, provider),
    FOREIGN KEY (application, revision, provider, cycle, attempt)
        REFERENCES verification_check(application, revision, provider, cycle, attempt)
);

-- +goose StatementBegin
CREATE FUNCTION check_verification_reviewer() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM party_application a
        WHERE a.reference = NEW.application AND a.revision = NEW.revision AND a.state = 'held'
          AND a.owner <> NEW.decided_by AND a.maker <> NEW.decided_by
          AND NOT EXISTS (SELECT 1 FROM party_application_contributor c
                          WHERE c.application = a.reference AND c.principal = NEW.decided_by)
    ) THEN
        RAISE EXCEPTION 'invalid verification reviewer or application';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER independent_verification_review BEFORE INSERT ON verification_review
    FOR EACH ROW EXECUTE FUNCTION check_verification_reviewer();
CREATE TRIGGER immutable_verification_review BEFORE UPDATE OR DELETE ON verification_review
    FOR EACH ROW EXECUTE FUNCTION reject_history_record_mutation();

-- +goose Down
DROP TABLE verification_review;
DROP FUNCTION check_verification_reviewer();
