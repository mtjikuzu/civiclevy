-- +goose Up
-- Serial numbers change on replacement. Keep a stable order across all
-- credential changes for the taxpayer, including concurrent issuers.
CREATE TABLE credential_stream (
    taxpayer text PRIMARY KEY REFERENCES taxpayer(reference),
    revision integer NOT NULL CHECK (revision > 0)
);

-- Lapse is independent of revocation and never sets a status-list bit.
ALTER TABLE issued_credential
    ADD COLUMN revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    ADD COLUMN expiry_recorded_at timestamptz;

-- +goose StatementBegin
CREATE FUNCTION guard_credential_revocation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'revoked credential cannot become valid' USING ERRCODE = '23514';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER guard_credential_revocation BEFORE UPDATE OF status ON issued_credential
    FOR EACH ROW WHEN (OLD.status = 'invalid' AND NEW.status <> OLD.status)
    EXECUTE FUNCTION guard_credential_revocation();

-- +goose StatementBegin
CREATE FUNCTION guard_suspension_clearance() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF (NEW.state = 'executed' AND OLD.state <> 'cleared')
        OR (NEW.state IN ('cleared', 'executed') AND
            (SELECT count(*) FROM suspension_check
             WHERE case_ref = OLD.reference AND outcome = 'passed') <> 3)
        OR OLD.state IN ('executed', 'rejected', 'withdrawn') THEN
        RAISE EXCEPTION 'invalid suspension clearance transition' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER guard_suspension_clearance BEFORE UPDATE OF state ON suspension_case
    FOR EACH ROW WHEN (OLD.state <> NEW.state)
    EXECUTE FUNCTION guard_suspension_clearance();

-- +goose Down
DROP TRIGGER guard_suspension_clearance ON suspension_case;
DROP FUNCTION guard_suspension_clearance();
DROP TRIGGER guard_credential_revocation ON issued_credential;
DROP FUNCTION guard_credential_revocation();
ALTER TABLE issued_credential DROP COLUMN expiry_recorded_at, DROP COLUMN revision;
DROP TABLE credential_stream;
