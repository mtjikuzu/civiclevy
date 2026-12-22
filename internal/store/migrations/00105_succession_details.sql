-- +goose Up
-- Issuance is optional. A type reference is not itself a FIN.
ALTER TABLE type_registration ADD COLUMN fin text UNIQUE CHECK (btrim(fin) <> '');

-- Leave unknown historical facts null. The existing immutable_succession
-- trigger protects every detail other than the decision fields.
ALTER TABLE business_succession
    DROP CONSTRAINT business_succession_kind_check,
    ADD CONSTRAINT business_succession_kind_check CHECK (
        kind IN ('acquisition', 'merger', 'demerger', 'incorporation', 'inheritance')
    ),
    ADD COLUMN predecessor_trading_name text,
    ADD COLUMN predecessor_trading_names text[],
    ADD COLUMN predecessor_fin text,
    ADD COLUMN going_concern boolean;

-- +goose Down
ALTER TABLE business_succession
    DROP CONSTRAINT business_succession_kind_check,
    ADD CONSTRAINT business_succession_kind_check CHECK (kind IN ('acquisition', 'merger')),
    DROP COLUMN predecessor_trading_name,
    DROP COLUMN predecessor_trading_names,
    DROP COLUMN predecessor_fin,
    DROP COLUMN going_concern;
ALTER TABLE type_registration DROP COLUMN fin;
