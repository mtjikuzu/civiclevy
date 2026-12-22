-- +goose Up
CREATE TABLE emergency_grant (
    reference text PRIMARY KEY,
    taxpayer text NOT NULL REFERENCES taxpayer(reference),
    issuer text NOT NULL,
    officer text NOT NULL CHECK (length(btrim(officer)) > 0 AND officer <> issuer),
    action text NOT NULL CHECK (action = 'read'),
    purpose text NOT NULL CHECK (length(btrim(purpose)) > 0),
    justification text NOT NULL CHECK (length(btrim(justification)) > 0),
    issued_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL CHECK (expires_at > issued_at),
    pack_edition text NOT NULL
);

CREATE TRIGGER emergency_grant_immutable BEFORE UPDATE OR DELETE ON emergency_grant
    FOR EACH ROW EXECUTE FUNCTION reject_history_record_mutation();

-- +goose Down
DROP TABLE emergency_grant;
