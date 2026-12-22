-- +goose Up
CREATE TABLE account_binding_challenge (
    actor text PRIMARY KEY CHECK (actor <> ''),
    party text NOT NULL REFERENCES party(reference),
    revision integer NOT NULL CHECK (revision > 0),
    proof text NOT NULL CHECK (proof <> ''),
    expires_at timestamptz NOT NULL
);

CREATE INDEX binding_failures ON audit_record (actor, recorded_at DESC)
    WHERE reason = 'binding_refused';

-- +goose Down
DROP INDEX binding_failures;
DROP TABLE account_binding_challenge;
