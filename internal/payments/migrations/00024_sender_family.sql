-- +goose Up
-- One row per message family that may move from the simulated sender to the
-- real Payments module. A family starts simulated and only moves to real once.
CREATE TABLE payments.sender_family (
    family      text        PRIMARY KEY CHECK (family IN ('clearing', 'refund', 'plan', 'tourist_refund')),
    state       text        NOT NULL DEFAULT 'simulated' CHECK (state IN ('simulated', 'real')),
    switched_at timestamptz,
    revision    integer     NOT NULL DEFAULT 1 CHECK (revision > 0),
    CHECK ((state = 'real') = (switched_at IS NOT NULL))
);

INSERT INTO payments.sender_family (family)
VALUES ('clearing'), ('refund'), ('plan'), ('tourist_refund');

-- A Payments record wrapped around a reference that already existed when the
-- family became real. Adoption never mints a new reference.
CREATE TABLE payments.sender_family_adoption (
    family     text        NOT NULL REFERENCES payments.sender_family(family),
    reference  text        NOT NULL CHECK (length(btrim(reference)) > 0),
    adopted_at timestamptz NOT NULL,
    adopted_by text        NOT NULL CHECK (length(btrim(adopted_by)) > 0),
    revision   integer     NOT NULL DEFAULT 1 CHECK (revision > 0),
    PRIMARY KEY (family, reference)
);

-- +goose StatementBegin
CREATE FUNCTION payments.guard_sender_family() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'sender_family rows cannot be deleted';
    END IF;
    IF OLD.state = 'real' THEN
        RAISE EXCEPTION 'a real sender_family cannot change state';
    END IF;
    IF NEW.family IS DISTINCT FROM OLD.family THEN
        RAISE EXCEPTION 'a sender family name cannot change';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER sender_family_guard
    BEFORE UPDATE OR DELETE ON payments.sender_family
    FOR EACH ROW EXECUTE FUNCTION payments.guard_sender_family();

ALTER TABLE payments.sender_family OWNER TO civiclevy_owner;
ALTER TABLE payments.sender_family_adoption OWNER TO civiclevy_owner;
ALTER FUNCTION payments.guard_sender_family() OWNER TO civiclevy_owner;
REVOKE ALL ON payments.sender_family, payments.sender_family_adoption
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
REVOKE ALL ON FUNCTION payments.guard_sender_family()
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;

GRANT SELECT ON payments.sender_family TO civiclevy_payments_runtime;
GRANT UPDATE (state, switched_at, revision) ON payments.sender_family
    TO civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.sender_family_adoption TO civiclevy_payments_runtime;
GRANT EXECUTE ON FUNCTION payments.guard_sender_family() TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.sender_family_adoption;
DROP TABLE payments.sender_family;
DROP FUNCTION payments.guard_sender_family();
