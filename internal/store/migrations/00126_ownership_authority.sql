-- +goose Up
-- One row per investigator and authorised graph root. Only trusted
-- provisioning writes these grants, never the caller of either read API.
CREATE TABLE ownership_authority (
    actor text NOT NULL CHECK (length(btrim(actor)) > 0),
    taxpayer text NOT NULL REFERENCES taxpayer(reference),
    kind text NOT NULL CHECK (kind IN ('warrant', 'agreement')),
    reference text NOT NULL CHECK (length(btrim(reference)) > 0),
    valid_from timestamptz NOT NULL,
    valid_until timestamptz NOT NULL CHECK (valid_until > valid_from),
    PRIMARY KEY (actor, taxpayer, kind, reference)
);

-- +goose Down
DROP TABLE ownership_authority;
