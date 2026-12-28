-- +goose Up
-- A refund reservation may shrink to a lower positive amount. Keep the
-- projected credit balance in step by releasing only the difference. Any
-- other change to an active reservation still fails closed.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION accounting.project_credit_reservation() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        UPDATE accounting.credit_balance SET reserved_minor = reserved_minor + NEW.amount_minor
         WHERE credit_id = NEW.credit_id;
    ELSIF OLD.state = 'active' AND NEW.state = 'active' THEN
        IF NEW.amount_minor >= OLD.amount_minor OR NEW.credit_id <> OLD.credit_id
           OR NEW.purpose <> OLD.purpose OR NEW.reference <> OLD.reference
           OR NEW.reserved_at <> OLD.reserved_at OR NEW.ended_at IS NOT NULL THEN
            RAISE EXCEPTION 'invalid reservation transition' USING ERRCODE = 'check_violation';
        END IF;
        UPDATE accounting.credit_balance
           SET reserved_minor = reserved_minor - (OLD.amount_minor - NEW.amount_minor)
         WHERE credit_id = OLD.credit_id;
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

GRANT UPDATE (amount_minor) ON accounting.credit_reservation TO civiclevy_accounting_runtime;

-- Applied reductions by target amount. A repeated instruction to the amount
-- already in place is a replay; any other equal or higher amount is invalid.
CREATE TABLE accounting.refund_reduction (
    refund_id bigint NOT NULL REFERENCES accounting.request(id),
    amount_minor bigint NOT NULL CHECK (amount_minor > 0),
    reduced_at timestamptz NOT NULL,
    PRIMARY KEY (refund_id, amount_minor)
);
ALTER TABLE accounting.refund_reduction OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.refund_reduction FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.refund_reduction TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.refund_reduction;
REVOKE UPDATE (amount_minor) ON accounting.credit_reservation FROM civiclevy_accounting_runtime;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION accounting.project_credit_reservation() RETURNS trigger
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
