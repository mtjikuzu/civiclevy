-- +goose Up
-- Only the journal projects spent credit. Reservations reduce what the
-- next debit can use without changing either side of the ledger.
ALTER TABLE accounting.credit_balance
    ADD COLUMN reserved_minor bigint NOT NULL DEFAULT 0 CHECK (reserved_minor >= 0),
    ADD COLUMN available_minor bigint GENERATED ALWAYS AS
        (granted_minor - spent_minor - reserved_minor) STORED,
    ADD CONSTRAINT credit_reserved CHECK (reserved_minor = 0 OR reserved_minor <= granted_minor - spent_minor);

CREATE TABLE accounting.credit_reservation (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    credit_id bigint NOT NULL REFERENCES accounting.credit_balance(credit_id),
    purpose text NOT NULL CHECK (btrim(purpose) <> ''),
    reference text NOT NULL CHECK (btrim(reference) <> ''),
    amount_minor bigint NOT NULL CHECK (amount_minor > 0),
    state text NOT NULL DEFAULT 'active',
    revision integer NOT NULL DEFAULT 1,
    reserved_at timestamptz NOT NULL,
    ended_at timestamptz,
    UNIQUE (purpose, reference, credit_id),
    CHECK ((state = 'active' AND revision = 1 AND ended_at IS NULL)
        OR (state IN ('consumed', 'released') AND revision = 2 AND ended_at IS NOT NULL AND ended_at >= reserved_at))
);
CREATE INDEX reservation_by_credit ON accounting.credit_reservation (credit_id, reserved_at);

-- +goose StatementBegin
CREATE FUNCTION accounting.project_credit_reservation() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        UPDATE accounting.credit_balance SET reserved_minor = reserved_minor + NEW.amount_minor
         WHERE credit_id = NEW.credit_id;
    ELSE
        IF OLD.state <> 'active' OR NEW.state = 'active' THEN
            RAISE EXCEPTION 'invalid reservation transition' USING ERRCODE = 'check_violation';
        END IF;
        UPDATE accounting.credit_balance SET reserved_minor = reserved_minor - OLD.amount_minor
         WHERE credit_id = OLD.credit_id;
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER project_credit_reservation AFTER INSERT OR UPDATE ON accounting.credit_reservation
    FOR EACH ROW EXECUTE FUNCTION accounting.project_credit_reservation();

ALTER TABLE accounting.credit_reservation OWNER TO civiclevy_owner;
ALTER FUNCTION accounting.project_credit_reservation() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION accounting.project_credit_reservation()
    FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
REVOKE ALL ON accounting.credit_reservation FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT (credit_id, purpose, reference, amount_minor, reserved_at), UPDATE (state, revision, ended_at)
    ON accounting.credit_reservation TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.credit_reservation;
DROP FUNCTION accounting.project_credit_reservation();
ALTER TABLE accounting.credit_balance DROP COLUMN available_minor, DROP COLUMN reserved_minor;
