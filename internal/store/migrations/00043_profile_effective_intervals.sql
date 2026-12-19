-- +goose Up
-- Effective-dated knowledge for approved profile revisions. Each row points at
-- the immutable party_profile_version snapshot and carries both the effective
-- date and the time the revision was recorded. Corrections append new rows;
-- earlier rows are never rewritten or deleted.
CREATE TABLE profile_effective_interval (
    party          text        NOT NULL REFERENCES party(reference),
    revision       integer     NOT NULL CHECK (revision >= 1),
    application    text        NOT NULL DEFAULT '',
    effective_date date        NOT NULL,
    recorded_at    timestamptz NOT NULL,
    PRIMARY KEY (party, revision)
);

CREATE INDEX profile_effective_interval_lookup_idx
    ON profile_effective_interval (party, effective_date DESC, recorded_at DESC, revision DESC);

CREATE INDEX profile_effective_interval_recorded_idx
    ON profile_effective_interval (party, recorded_at, effective_date);

-- One indexed protected field change per changed profile attribute. Values are
-- sealed; only field identifiers and change metadata are exposed to audit.
CREATE TABLE profile_effective_change (
    party             text        NOT NULL REFERENCES party(reference),
    revision          integer     NOT NULL CHECK (revision >= 1),
    field_path        text        NOT NULL CHECK (length(field_path) > 0),
    application       text        NOT NULL DEFAULT '',
    change_set        text        NOT NULL DEFAULT '',
    effective_date    date        NOT NULL,
    recorded_at       timestamptz NOT NULL,
    before_ciphertext bytea       NOT NULL,
    after_ciphertext  bytea       NOT NULL,
    PRIMARY KEY (party, revision, field_path),
    CONSTRAINT profile_effective_change_revision_fk
        FOREIGN KEY (party, revision) REFERENCES profile_effective_interval(party, revision)
);

CREATE INDEX profile_effective_change_lookup_idx
    ON profile_effective_change (party, field_path, effective_date DESC, recorded_at DESC, revision DESC);

CREATE INDEX profile_effective_change_recorded_idx
    ON profile_effective_change (party, recorded_at, effective_date);

-- +goose StatementBegin
CREATE FUNCTION reject_profile_effective_mutation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'profile effective records are immutable';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER profile_effective_interval_no_mutation
    BEFORE UPDATE OR DELETE ON profile_effective_interval
    FOR EACH ROW
    EXECUTE FUNCTION reject_profile_effective_mutation();

CREATE TRIGGER profile_effective_change_no_mutation
    BEFORE UPDATE OR DELETE ON profile_effective_change
    FOR EACH ROW
    EXECUTE FUNCTION reject_profile_effective_mutation();

-- +goose Down
DROP TRIGGER IF EXISTS profile_effective_change_no_mutation ON profile_effective_change;
DROP TRIGGER IF EXISTS profile_effective_interval_no_mutation ON profile_effective_interval;
DROP FUNCTION IF EXISTS reject_profile_effective_mutation();
DROP INDEX IF EXISTS profile_effective_change_recorded_idx;
DROP INDEX IF EXISTS profile_effective_change_lookup_idx;
DROP TABLE profile_effective_change;
DROP INDEX IF EXISTS profile_effective_interval_recorded_idx;
DROP INDEX IF EXISTS profile_effective_interval_lookup_idx;
DROP TABLE profile_effective_interval;
