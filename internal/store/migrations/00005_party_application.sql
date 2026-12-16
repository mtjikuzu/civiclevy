-- +goose Up
CREATE TABLE party_application (
    reference    text        PRIMARY KEY,
    kind         text        NOT NULL CHECK (kind IN ('individual', 'organisation')),
    purpose      text        NOT NULL CHECK (purpose IN ('full', 'light')),
    state        text        NOT NULL CHECK (state IN ('draft')),
    owner        text        NOT NULL DEFAULT '',
    source       text        NOT NULL CHECK (source IN ('self_service', 'assisted')),
    maker        text        NOT NULL,
    office       text        NOT NULL,
    pack_version text        NOT NULL,
    revision     integer     NOT NULL CHECK (revision >= 1),
    created_at   timestamptz NOT NULL,
    updated_at   timestamptz NOT NULL
);

CREATE TABLE party_application_version (
    application text        NOT NULL REFERENCES party_application(reference),
    revision    integer     NOT NULL CHECK (revision >= 1),
    profile     jsonb       NOT NULL,
    recorded_at timestamptz NOT NULL,
    PRIMARY KEY (application, revision)
);

CREATE TABLE party_application_contributor (
    application text NOT NULL REFERENCES party_application(reference),
    principal   text NOT NULL,
    PRIMARY KEY (application, principal)
);

-- +goose Down
DROP TABLE party_application_contributor;
DROP TABLE party_application_version;
DROP TABLE party_application;
