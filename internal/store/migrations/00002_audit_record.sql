-- +goose Up
CREATE TABLE audit_record (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    actor       text        NOT NULL,
    office      text        NOT NULL,
    request_id  text        NOT NULL,
    action      text        NOT NULL,
    target      text        NOT NULL,
    outcome     text        NOT NULL,
    reason      text        NOT NULL,
    recorded_at timestamptz NOT NULL
);

-- +goose StatementBegin
CREATE FUNCTION reject_audit_record_mutation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'audit_record is append-only';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER audit_record_no_mutation
    BEFORE UPDATE OR DELETE ON audit_record
    FOR EACH ROW
    EXECUTE FUNCTION reject_audit_record_mutation();

-- +goose Down
DROP TRIGGER IF EXISTS audit_record_no_mutation ON audit_record;
DROP FUNCTION IF EXISTS reject_audit_record_mutation();
DROP TABLE audit_record;
