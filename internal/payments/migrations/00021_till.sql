-- +goose Up
-- A cash till and its cashier sessions. A supervisor prepares a session with an
-- opening float, the cashier opens it without seeing the float, and a session
-- moves only between prepared, open and suspended. A till has at most one open
-- session and a cashier has at most one open session.
CREATE TABLE payments.till (
    reference text PRIMARY KEY CHECK (length(btrim(reference)) > 0),
    office text NOT NULL CHECK (length(btrim(office)) > 0),
    created_at timestamptz NOT NULL
);

CREATE TABLE payments.till_session (
    reference text PRIMARY KEY CHECK (length(btrim(reference)) > 0),
    till text NOT NULL REFERENCES payments.till(reference),
    supervisor text NOT NULL CHECK (length(btrim(supervisor)) > 0),
    cashier text NOT NULL DEFAULT '',
    float_amount text NOT NULL CHECK (float_amount ~ '^[0-9]{1,14}(\.[0-9]{1,9})?$'),
    pack_version text NOT NULL CHECK (length(btrim(pack_version)) > 0),
    state text NOT NULL CHECK (state IN ('prepared', 'open', 'suspended')),
    suspension_cause text NOT NULL DEFAULT ''
        CHECK (suspension_cause IN ('', 'manual', 'logout', 'forced')),
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    prepared_at timestamptz NOT NULL,
    opened_at timestamptz,
    suspended_at timestamptz,
    updated_at timestamptz NOT NULL,
    CHECK (cashier = '' OR cashier <> supervisor),
    CHECK (
        (state = 'prepared' AND cashier = '' AND opened_at IS NULL
            AND suspended_at IS NULL AND suspension_cause = '')
        OR (state = 'open' AND length(btrim(cashier)) > 0 AND opened_at IS NOT NULL
            AND suspended_at IS NULL AND suspension_cause = '')
        OR (state = 'suspended' AND length(btrim(cashier)) > 0 AND opened_at IS NOT NULL
            AND suspended_at IS NOT NULL AND length(btrim(suspension_cause)) > 0)
    )
);

CREATE UNIQUE INDEX till_session_open_till ON payments.till_session (till)
    WHERE state = 'open';
CREATE UNIQUE INDEX till_session_open_cashier ON payments.till_session (cashier)
    WHERE state = 'open';
CREATE INDEX till_session_till_idx ON payments.till_session (till, prepared_at, reference);

-- +goose StatementBegin
CREATE FUNCTION payments.guard_till_session_transition() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF NEW.reference IS DISTINCT FROM OLD.reference
       OR NEW.till IS DISTINCT FROM OLD.till
       OR NEW.supervisor IS DISTINCT FROM OLD.supervisor
       OR NEW.float_amount IS DISTINCT FROM OLD.float_amount
       OR NEW.prepared_at IS DISTINCT FROM OLD.prepared_at THEN
        RAISE EXCEPTION 'till session identity and float are immutable';
    END IF;
    IF NEW.state IS DISTINCT FROM OLD.state AND NOT (
        (OLD.state = 'prepared' AND NEW.state = 'open')
        OR (OLD.state = 'open' AND NEW.state = 'suspended')
        OR (OLD.state = 'suspended' AND NEW.state = 'open')
    ) THEN
        RAISE EXCEPTION 'invalid till session transition';
    END IF;
    IF NEW.revision <= OLD.revision THEN
        RAISE EXCEPTION 'till session revision must advance';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER till_session_transition_guard
    BEFORE UPDATE ON payments.till_session
    FOR EACH ROW EXECUTE FUNCTION payments.guard_till_session_transition();

ALTER TABLE payments.till OWNER TO civiclevy_owner;
ALTER TABLE payments.till_session OWNER TO civiclevy_owner;
ALTER FUNCTION payments.guard_till_session_transition() OWNER TO civiclevy_owner;
REVOKE ALL ON payments.till, payments.till_session
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
REVOKE ALL ON FUNCTION payments.guard_till_session_transition()
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.till TO civiclevy_payments_runtime;
GRANT SELECT, INSERT, UPDATE ON payments.till_session TO civiclevy_payments_runtime;
GRANT EXECUTE ON FUNCTION payments.guard_till_session_transition()
    TO civiclevy_payments_runtime;

-- +goose Down
DROP TRIGGER till_session_transition_guard ON payments.till_session;
DROP FUNCTION payments.guard_till_session_transition();
DROP TABLE payments.till_session;
DROP TABLE payments.till;
