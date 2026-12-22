-- +goose Up
-- Preserve existing references, history targets and customs enquiry semantics.
ALTER TABLE customs_trader_code RENAME TO secondary_identifier;
ALTER TABLE secondary_identifier RENAME COLUMN customs_code TO value;
DROP INDEX customs_trader_code_active_code;
DROP INDEX customs_trader_code_active_taxpayer;
ALTER TABLE secondary_identifier
    DROP CONSTRAINT customs_trader_code_state_check,
    ADD COLUMN kind text NOT NULL DEFAULT 'customs' CHECK (kind <> ''),
    ADD CONSTRAINT secondary_state CHECK (state IN ('active','revoked','historical')),
    ADD UNIQUE (kind, value);
CREATE UNIQUE INDEX secondary_active_holder ON secondary_identifier(taxpayer,kind)
    WHERE state = 'active';

CREATE VIEW customs_trader_code AS
    SELECT reference, taxpayer, value AS customs_code, state, pack_version, revision, created_at
    FROM secondary_identifier WHERE kind = 'customs' WITH CHECK OPTION;

CREATE TABLE secondary_sequence (
    kind text PRIMARY KEY,
    last_value bigint NOT NULL CHECK (last_value > 0)
);

CREATE TABLE secondary_change (
    reference text PRIMARY KEY,
    taxpayer text NOT NULL REFERENCES taxpayer(reference),
    kind text NOT NULL CHECK (kind <> ''),
    value text NOT NULL CHECK (value <> ''),
    proposed text NOT NULL CHECK (proposed IN ('active','revoked','historical')),
    reason text NOT NULL CHECK (btrim(reason) <> ''),
    pack_version text NOT NULL,
    maker text NOT NULL,
    decided_by text CHECK (decided_by IS DISTINCT FROM maker),
    decision text NOT NULL DEFAULT 'pending',
    revision integer NOT NULL DEFAULT 1,
    CHECK ((decision = 'pending' AND decided_by IS NULL AND revision = 1)
        OR (decision IN ('approved','rejected') AND decided_by IS NOT NULL AND revision = 2))
);
CREATE INDEX secondary_pending_by_taxpayer ON secondary_change(taxpayer) WHERE decision = 'pending';

-- +goose Down
DROP TABLE secondary_change;
DROP TABLE secondary_sequence;
DROP VIEW customs_trader_code;
DROP INDEX secondary_active_holder;
DELETE FROM secondary_identifier WHERE kind <> 'customs' OR state <> 'active';
ALTER TABLE secondary_identifier
    DROP COLUMN kind,
    DROP CONSTRAINT secondary_state,
    ADD CONSTRAINT customs_trader_code_state_check CHECK (state = 'active');
ALTER TABLE secondary_identifier RENAME COLUMN value TO customs_code;
ALTER TABLE secondary_identifier RENAME TO customs_trader_code;
CREATE UNIQUE INDEX customs_trader_code_active_code ON customs_trader_code(customs_code);
CREATE UNIQUE INDEX customs_trader_code_active_taxpayer ON customs_trader_code(taxpayer);
