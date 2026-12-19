-- +goose Up
-- One append-only row for every protected before/after pair or version
-- reference written through the common audit writer. Each row carries the
-- mutation context resolved once for the mutation: actor identity, role,
-- channel, IP address or device fingerprint, timestamp and reason.
CREATE TABLE mutation_audit (
    id                    bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    mutation_id           text        NOT NULL CHECK (length(mutation_id) > 0),
    target                text        NOT NULL CHECK (length(target) > 0),
    target_kind           text        NOT NULL DEFAULT '',
    target_revision       integer,
    action                text        NOT NULL CHECK (length(action) > 0),
    outcome               text        NOT NULL DEFAULT '',
    purpose               text        NOT NULL DEFAULT '',
    actor                 text        NOT NULL,
    role                  text        NOT NULL DEFAULT '',
    channel               text        NOT NULL DEFAULT '',
    ip_address            text        NOT NULL DEFAULT '',
    device_fingerprint    text        NOT NULL DEFAULT '',
    recorded_at           timestamptz NOT NULL,
    reason                text        NOT NULL DEFAULT '',
    correlation_reference text        NOT NULL DEFAULT '',
    sequence              integer     NOT NULL DEFAULT 0,
    field_path            text        NOT NULL DEFAULT '',
    before_ciphertext     bytea       NOT NULL DEFAULT ''::bytea,
    after_ciphertext      bytea       NOT NULL DEFAULT ''::bytea,
    version_reference     text        NOT NULL DEFAULT '',
    CONSTRAINT mutation_audit_subject_check
        CHECK (field_path <> '' OR version_reference <> ''),
    CONSTRAINT mutation_audit_address_check
        CHECK (NOT (ip_address <> '' AND device_fingerprint <> ''))
);

CREATE UNIQUE INDEX mutation_audit_pair_key
    ON mutation_audit (mutation_id, field_path)
    WHERE field_path <> '';

CREATE INDEX mutation_audit_target_idx
    ON mutation_audit (target, id);

-- +goose StatementBegin
CREATE FUNCTION reject_mutation_audit_mutation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'mutation_audit is append-only';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER mutation_audit_no_mutation
    BEFORE UPDATE OR DELETE ON mutation_audit
    FOR EACH ROW
    EXECUTE FUNCTION reject_mutation_audit_mutation();

-- +goose Down
DROP TRIGGER IF EXISTS mutation_audit_no_mutation ON mutation_audit;
DROP FUNCTION IF EXISTS reject_mutation_audit_mutation();
DROP INDEX IF EXISTS mutation_audit_target_idx;
DROP INDEX IF EXISTS mutation_audit_pair_key;
DROP TABLE mutation_audit;
