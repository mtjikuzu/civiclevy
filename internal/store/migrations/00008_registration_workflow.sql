-- +goose Up
ALTER TABLE party_application DROP CONSTRAINT IF EXISTS party_application_state_check;
ALTER TABLE party_application
    ADD CONSTRAINT party_application_state_check
    CHECK (state IN ('draft', 'submitted', 'held', 'returned', 'rejected', 'approved', 'completed', 'cancelled'));

ALTER TABLE party_application ADD COLUMN lineage text NOT NULL DEFAULT '';
UPDATE party_application SET lineage = reference WHERE length(lineage) = 0;
ALTER TABLE party_application ADD CONSTRAINT party_application_lineage_nonempty CHECK (length(lineage) > 0);
ALTER TABLE party_application ADD COLUMN holds text[] NOT NULL DEFAULT '{}';
ALTER TABLE party_application ADD COLUMN party_ref text NOT NULL DEFAULT '';
ALTER TABLE party_application ADD COLUMN taxpayer_ref text NOT NULL DEFAULT '';
ALTER TABLE party_application ADD COLUMN submitted_at timestamptz;
ALTER TABLE party_application ADD COLUMN completed_at timestamptz;

CREATE TABLE party (
    reference    text        PRIMARY KEY,
    application  text        NOT NULL UNIQUE REFERENCES party_application(reference),
    kind         text        NOT NULL CHECK (kind IN ('individual', 'organisation')),
    owner        text        NOT NULL DEFAULT '',
    office       text        NOT NULL CHECK (length(office) > 0),
    pack_version text        NOT NULL CHECK (length(pack_version) > 0),
    revision     integer     NOT NULL CHECK (revision >= 1),
    display_name text        NOT NULL CHECK (length(display_name) > 0),
    created_at   timestamptz NOT NULL,
    updated_at   timestamptz NOT NULL
);

CREATE INDEX party_owner_idx ON party (owner) WHERE owner <> '';

CREATE TABLE party_profile_version (
    party       text        NOT NULL REFERENCES party(reference),
    revision    integer     NOT NULL CHECK (revision >= 1),
    profile     jsonb       NOT NULL,
    recorded_at timestamptz NOT NULL,
    PRIMARY KEY (party, revision)
);

CREATE TABLE registration_decision (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    target          text        NOT NULL REFERENCES party_application(reference),
    target_revision integer     NOT NULL CHECK (target_revision >= 1),
    action          text        NOT NULL CHECK (action IN ('submitted', 'held', 'returned', 'rejected', 'approved', 'withdrawn', 'revised')),
    actor           text        NOT NULL CHECK (length(actor) > 0),
    office          text        NOT NULL CHECK (length(office) > 0),
    reason          text        NOT NULL DEFAULT '',
    recorded_at     timestamptz NOT NULL,
    pack_version    text        NOT NULL CHECK (length(pack_version) > 0)
);

CREATE INDEX registration_decision_target_idx ON registration_decision (target, id);

-- +goose Down
DROP TABLE registration_decision;
DROP TABLE party_profile_version;
DROP INDEX party_owner_idx;
DROP TABLE party;
ALTER TABLE party_application DROP COLUMN completed_at;
ALTER TABLE party_application DROP COLUMN submitted_at;
ALTER TABLE party_application DROP COLUMN taxpayer_ref;
ALTER TABLE party_application DROP COLUMN party_ref;
ALTER TABLE party_application DROP COLUMN holds;
ALTER TABLE party_application DROP CONSTRAINT party_application_lineage_nonempty;
ALTER TABLE party_application DROP COLUMN lineage;
ALTER TABLE party_application DROP CONSTRAINT party_application_state_check;
ALTER TABLE party_application
    ADD CONSTRAINT party_application_state_check
    CHECK (state IN ('draft'));
