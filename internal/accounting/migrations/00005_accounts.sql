-- +goose Up
CREATE TABLE accounting.ledger_account (
    code           text PRIMARY KEY CHECK (btrim(code) <> ''),
    name           text NOT NULL CHECK (btrim(name) <> ''),
    -- A validated pack can list a child before its parent.
    parent         text REFERENCES accounting.ledger_account(code) DEFERRABLE INITIALLY DEFERRED,
    level          integer NOT NULL CHECK (level BETWEEN 1 AND 9),
    class          text NOT NULL CHECK (class IN ('asset', 'liability', 'net_assets', 'revenue', 'expense')),
    normal_side    text NOT NULL CHECK (normal_side IN ('debit', 'credit')),
    leaf           boolean NOT NULL,
    taxpayer_level boolean NOT NULL,
    component      text NOT NULL,
    manual_allowed boolean NOT NULL,
    gfs_code       text NOT NULL CHECK (btrim(gfs_code) <> ''),
    active         boolean NOT NULL,
    CHECK ((level = 1) = (parent IS NULL))
);

-- +goose StatementBegin
CREATE FUNCTION accounting.guard_ledger_account() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF (NEW.class, NEW.normal_side, NEW.level) IS DISTINCT FROM
       (OLD.class, OLD.normal_side, OLD.level) THEN
        RAISE EXCEPTION 'ledger account % cannot change class, normal side or level', OLD.code;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER ledger_account_structure
    BEFORE UPDATE ON accounting.ledger_account
    FOR EACH ROW EXECUTE FUNCTION accounting.guard_ledger_account();

CREATE TABLE accounting.taxpayer_account (
    id                     bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    account_reference      text GENERATED ALWAYS AS ('ACC-' || id::text) STORED UNIQUE,
    registration_reference text NOT NULL CHECK (btrim(registration_reference) <> ''),
    taxpayer_reference     text NOT NULL CHECK (btrim(taxpayer_reference) <> ''),
    tax_type               text NOT NULL CHECK (btrim(tax_type) <> ''),
    currency               text NOT NULL CHECK (btrim(currency) <> ''),
    revision               integer NOT NULL DEFAULT 0 CHECK (revision >= 0),
    UNIQUE (registration_reference, tax_type, currency)
);

ALTER TABLE accounting.ledger_account OWNER TO civiclevy_owner;
ALTER TABLE accounting.taxpayer_account OWNER TO civiclevy_owner;
ALTER FUNCTION accounting.guard_ledger_account() OWNER TO civiclevy_owner;

REVOKE ALL ON accounting.ledger_account, accounting.taxpayer_account
    FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
REVOKE ALL ON FUNCTION accounting.guard_ledger_account() FROM PUBLIC, civiclevy_runtime;
GRANT SELECT, INSERT ON accounting.ledger_account, accounting.taxpayer_account TO civiclevy_accounting_runtime;
GRANT UPDATE (name, parent, level, class, normal_side, leaf, taxpayer_level, component, manual_allowed, gfs_code, active)
    ON accounting.ledger_account TO civiclevy_accounting_runtime;
GRANT EXECUTE ON FUNCTION accounting.guard_ledger_account() TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.taxpayer_account;
DROP TABLE accounting.ledger_account;
DROP FUNCTION accounting.guard_ledger_account();
