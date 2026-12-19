-- +goose Up
-- One active separate customs trader code may be linked to each taxpayer and
-- each active code may belong to only one taxpayer. The unique indexes enforce
-- the strict one-to-one active mapping in both directions; the state check
-- guarantees every stored link is active.
CREATE TABLE customs_trader_code (
    reference     text        PRIMARY KEY,
    taxpayer      text        NOT NULL REFERENCES taxpayer(reference),
    customs_code  text        NOT NULL CHECK (length(customs_code) > 0),
    state         text        NOT NULL CHECK (state IN ('active')),
    pack_version  text        NOT NULL CHECK (length(pack_version) > 0),
    revision      integer     NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at    timestamptz NOT NULL
);

CREATE UNIQUE INDEX customs_trader_code_active_code
    ON customs_trader_code (customs_code);

CREATE UNIQUE INDEX customs_trader_code_active_taxpayer
    ON customs_trader_code (taxpayer);

-- +goose Down
DROP INDEX IF EXISTS customs_trader_code_active_taxpayer;
DROP INDEX IF EXISTS customs_trader_code_active_code;
DROP TABLE customs_trader_code;
