-- +goose Up
CREATE TABLE ownership_declaration (
    reference          text        PRIMARY KEY CHECK (length(reference) > 0),
    taxpayer           text        NOT NULL REFERENCES taxpayer(reference),
    party              text        NOT NULL REFERENCES party(reference),
    entity_kind        text        NOT NULL CHECK (entity_kind IN ('entity', 'trust')),
    state              text        NOT NULL CHECK (state IN ('submitted', 'approved')),
    version            integer     NOT NULL DEFAULT 0 CHECK (version >= 0),
    pack_version       text        NOT NULL CHECK (length(pack_version) > 0),
    threshold_percent  integer     NOT NULL CHECK (threshold_percent BETWEEN 0 AND 100),
    payload_ciphertext bytea       NOT NULL,
    submitted_by       text        NOT NULL CHECK (length(submitted_by) > 0),
    office             text        NOT NULL CHECK (length(office) > 0),
    submitted_at       timestamptz NOT NULL,
    decided_by         text        NOT NULL DEFAULT '',
    decided_at         timestamptz,
    CONSTRAINT ownership_declaration_decision_check CHECK (
        (state = 'submitted' AND length(decided_by) = 0 AND decided_at IS NULL)
        OR (state = 'approved' AND length(decided_by) > 0 AND decided_at IS NOT NULL)
    )
);

CREATE INDEX ownership_declaration_taxpayer_idx
    ON ownership_declaration (taxpayer, submitted_at, reference);

CREATE TABLE ownership_version (
    taxpayer           text        NOT NULL REFERENCES taxpayer(reference),
    version            integer     NOT NULL CHECK (version >= 1),
    declaration        text        NOT NULL REFERENCES ownership_declaration(reference),
    party              text        NOT NULL REFERENCES party(reference),
    entity_kind        text        NOT NULL CHECK (entity_kind IN ('entity', 'trust')),
    pack_version       text        NOT NULL CHECK (length(pack_version) > 0),
    threshold_percent  integer     NOT NULL CHECK (threshold_percent BETWEEN 0 AND 100),
    payload_ciphertext bytea       NOT NULL,
    approved_by        text        NOT NULL CHECK (length(approved_by) > 0),
    approved_at        timestamptz NOT NULL,
    PRIMARY KEY (taxpayer, version)
);

-- +goose StatementBegin
CREATE FUNCTION reject_ownership_version_mutation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'ownership_version is append-only';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER ownership_version_no_mutation
    BEFORE UPDATE OR DELETE ON ownership_version
    FOR EACH ROW
    EXECUTE FUNCTION reject_ownership_version_mutation();

-- +goose Down
DROP TRIGGER IF EXISTS ownership_version_no_mutation ON ownership_version;
DROP FUNCTION IF EXISTS reject_ownership_version_mutation();
DROP TABLE ownership_version;
DROP INDEX IF EXISTS ownership_declaration_taxpayer_idx;
DROP TABLE ownership_declaration;
