-- +goose Up
-- Dated, action- and tax-type-scoped mandate between a client taxpayer and a
-- verified representative taxpayer. Until is exclusive and the state machine
-- leaves terminal states untouched so an expiry is recorded once.
CREATE TABLE representative_mandate (
    reference            text        PRIMARY KEY CHECK (length(reference) > 0),
    client               text        NOT NULL REFERENCES taxpayer(reference),
    representative       text        NOT NULL REFERENCES taxpayer(reference),
    representative_agent text        NOT NULL REFERENCES representative_agent(reference),
    kind                 text        NOT NULL CHECK (length(kind) > 0),
    licence_reference    text        NOT NULL DEFAULT '',
    actions              text[]      NOT NULL DEFAULT '{}',
    tax_types            text[]      NOT NULL DEFAULT '{}',
    valid_from           date        NOT NULL,
    valid_until          date        NOT NULL,
    state                text        NOT NULL CHECK (state IN ('offered', 'accepted', 'declined', 'withdrawn', 'revoked', 'renounced', 'expired', 'ended')),
    granted_by           text        NOT NULL CHECK (length(granted_by) > 0),
    granted_at           timestamptz NOT NULL,
    accepted_by          text        NOT NULL DEFAULT '',
    accepted_at          timestamptz,
    ended_by             text        NOT NULL DEFAULT '',
    ended_at             timestamptz,
    end_reason           text        NOT NULL DEFAULT '',
    pack_version         text        NOT NULL CHECK (length(pack_version) > 0),
    revision             integer     NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at           timestamptz NOT NULL,
    updated_at           timestamptz NOT NULL,
    CONSTRAINT representative_mandate_distinct_parties CHECK (client <> representative),
    CONSTRAINT representative_mandate_valid_range CHECK (valid_until > valid_from)
);

CREATE UNIQUE INDEX representative_mandate_pair_active
    ON representative_mandate (client, representative)
    WHERE state IN ('offered', 'accepted');

CREATE INDEX representative_mandate_client_idx ON representative_mandate (client, created_at, reference);
CREATE INDEX representative_mandate_representative_idx ON representative_mandate (representative, state);

-- +goose Down
DROP INDEX IF EXISTS representative_mandate_representative_idx;
DROP INDEX IF EXISTS representative_mandate_client_idx;
DROP INDEX IF EXISTS representative_mandate_pair_active;
DROP TABLE representative_mandate;
