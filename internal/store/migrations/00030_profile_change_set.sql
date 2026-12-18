-- +goose Up
CREATE TABLE profile_change_set (
    reference            text        PRIMARY KEY CHECK (length(reference) > 0),
    application          text        NOT NULL REFERENCES party_application(reference),
    application_revision integer     NOT NULL CHECK (application_revision >= 1),
    party                text        NOT NULL REFERENCES party(reference),
    from_revision        integer     NOT NULL CHECK (from_revision >= 1),
    to_revision          integer     NOT NULL CHECK (to_revision >= 1),
    captured_at          timestamptz NOT NULL,
    CONSTRAINT profile_change_set_revision_pair_check
        CHECK (to_revision = from_revision + 1),
    CONSTRAINT profile_change_set_proposal_pair_key
        UNIQUE (application, application_revision, from_revision, to_revision)
);

CREATE TABLE profile_field_change (
    change_set          text  NOT NULL REFERENCES profile_change_set(reference),
    field_path          text  NOT NULL CHECK (length(field_path) > 0),
    before_ciphertext   bytea NOT NULL,
    after_ciphertext    bytea NOT NULL,
    evidence_references text[] NOT NULL DEFAULT '{}',
    PRIMARY KEY (change_set, field_path)
);

CREATE INDEX profile_change_set_party_pair_idx
    ON profile_change_set (party, from_revision, to_revision);

-- +goose StatementBegin
CREATE FUNCTION reject_profile_change_mutation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'profile change records are immutable';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER profile_change_set_no_mutation
    BEFORE UPDATE OR DELETE ON profile_change_set
    FOR EACH ROW
    EXECUTE FUNCTION reject_profile_change_mutation();

CREATE TRIGGER profile_field_change_no_mutation
    BEFORE UPDATE OR DELETE ON profile_field_change
    FOR EACH ROW
    EXECUTE FUNCTION reject_profile_change_mutation();

-- +goose Down
DROP TRIGGER IF EXISTS profile_field_change_no_mutation ON profile_field_change;
DROP TRIGGER IF EXISTS profile_change_set_no_mutation ON profile_change_set;
DROP FUNCTION IF EXISTS reject_profile_change_mutation();
DROP INDEX IF EXISTS profile_change_set_party_pair_idx;
DROP TABLE profile_field_change;
DROP TABLE profile_change_set;
