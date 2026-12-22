-- +goose Up
-- The empty reference is the taxpayer-wide account, including legacy rows.
ALTER TABLE type_registration ADD COLUMN branch_reference text NOT NULL DEFAULT '';
DROP INDEX type_registration_one_reserved_per_taxpayer_type;
CREATE UNIQUE INDEX type_registration_one_reserved_per_taxpayer_type
    ON type_registration (taxpayer, type, branch_reference)
    WHERE state IN ('pending', 'approved', 'active', 'suspended');

-- +goose StatementBegin
CREATE FUNCTION protect_sub_account() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.branch_reference <> OLD.branch_reference OR
       (OLD.fin IS NOT NULL AND NEW.fin IS DISTINCT FROM OLD.fin) THEN
        RAISE EXCEPTION 'issued account identity is immutable';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER immutable_sub_account BEFORE UPDATE OF fin, branch_reference ON type_registration
    FOR EACH ROW EXECUTE FUNCTION protect_sub_account();

-- +goose Down
DROP TRIGGER immutable_sub_account ON type_registration;
DROP FUNCTION protect_sub_account();
DROP INDEX type_registration_one_reserved_per_taxpayer_type;
CREATE UNIQUE INDEX type_registration_one_reserved_per_taxpayer_type
    ON type_registration (taxpayer, type)
    WHERE state IN ('pending', 'approved', 'active', 'suspended');
ALTER TABLE type_registration DROP COLUMN branch_reference;
