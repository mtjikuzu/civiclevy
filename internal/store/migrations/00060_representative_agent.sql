-- +goose Up
-- One verified representative role per taxpayer and kind. The link records the
-- validated representative role against an active full taxpayer; it grants no
-- access to clients until a later mandate binds a client.
CREATE TABLE representative_agent (
    reference       text        PRIMARY KEY CHECK (length(reference) > 0),
    taxpayer        text        NOT NULL REFERENCES taxpayer(reference),
    kind            text        NOT NULL CHECK (length(kind) > 0),
    practice_number text        NOT NULL DEFAULT '',
    state           text        NOT NULL CHECK (state IN ('verified')),
    pack_version    text        NOT NULL CHECK (length(pack_version) > 0),
    revision        integer     NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at      timestamptz NOT NULL
);

CREATE UNIQUE INDEX representative_agent_taxpayer_kind
    ON representative_agent (taxpayer, kind);

-- +goose Down
DROP INDEX IF EXISTS representative_agent_taxpayer_kind;
DROP TABLE representative_agent;
