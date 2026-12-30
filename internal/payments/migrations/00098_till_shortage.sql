-- +goose Up
-- A cashier closes a session blind by entering counted cash and cheques
-- without seeing the expected amount. The variance compares the counted cash
-- with the expected cash. A negative variance records a till shortage against
-- the cashier; a supervisor reconciles the closed session afterwards.
ALTER TABLE payments.till_session
    DROP CONSTRAINT till_session_state_check,
    DROP CONSTRAINT till_session_check1,
    ADD COLUMN counted_cash text,
    ADD COLUMN counted_cheques text,
    ADD COLUMN variance text,
    ADD COLUMN closed_at timestamptz,
    ADD COLUMN reconciled_at timestamptz,
    ADD COLUMN reconciled_by text NOT NULL DEFAULT '',
    ADD CONSTRAINT till_session_state_check
        CHECK (state IN ('prepared', 'open', 'suspended', 'closed_blind', 'reconciled')),
    ADD CONSTRAINT till_session_counted_cash_check
        CHECK (counted_cash IS NULL OR counted_cash ~ '^[0-9]{1,14}(\.[0-9]{1,9})?$'),
    ADD CONSTRAINT till_session_counted_cheques_check
        CHECK (counted_cheques IS NULL OR counted_cheques ~ '^[0-9]{1,14}(\.[0-9]{1,9})?$'),
    ADD CONSTRAINT till_session_variance_check
        CHECK (variance IS NULL OR variance ~ '^-?[0-9]{1,14}(\.[0-9]{1,9})?$'),
    ADD CONSTRAINT till_session_reconciled_by_check
        CHECK (reconciled_by = '' OR length(btrim(reconciled_by)) > 0),
    ADD CONSTRAINT till_session_check1 CHECK (
        (state = 'prepared' AND cashier = '' AND opened_at IS NULL
            AND suspended_at IS NULL AND suspension_cause = ''
            AND counted_cash IS NULL AND closed_at IS NULL AND reconciled_at IS NULL)
        OR (state = 'open' AND length(btrim(cashier)) > 0 AND opened_at IS NOT NULL
            AND suspended_at IS NULL AND suspension_cause = ''
            AND counted_cash IS NULL AND closed_at IS NULL AND reconciled_at IS NULL)
        OR (state = 'suspended' AND length(btrim(cashier)) > 0 AND opened_at IS NOT NULL
            AND suspended_at IS NOT NULL AND length(btrim(suspension_cause)) > 0
            AND counted_cash IS NULL AND closed_at IS NULL AND reconciled_at IS NULL)
        OR (state = 'closed_blind' AND length(btrim(cashier)) > 0 AND opened_at IS NOT NULL
            AND counted_cash IS NOT NULL AND variance IS NOT NULL AND closed_at IS NOT NULL
            AND reconciled_at IS NULL AND reconciled_by = '')
        OR (state = 'reconciled' AND length(btrim(cashier)) > 0 AND opened_at IS NOT NULL
            AND counted_cash IS NOT NULL AND variance IS NOT NULL AND closed_at IS NOT NULL
            AND reconciled_at IS NOT NULL AND length(btrim(reconciled_by)) > 0)
    );

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION payments.guard_till_session_transition() RETURNS trigger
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
        OR (OLD.state IN ('open', 'suspended') AND NEW.state = 'closed_blind')
        OR (OLD.state = 'closed_blind' AND NEW.state = 'reconciled')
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

CREATE TABLE payments.till_shortage (
    reference text PRIMARY KEY CHECK (length(btrim(reference)) > 0),
    session text NOT NULL UNIQUE REFERENCES payments.till_session(reference),
    cashier text NOT NULL CHECK (length(btrim(cashier)) > 0),
    amount text NOT NULL CHECK (amount ~ '^[0-9]{1,14}(\.[0-9]{1,9})?$'
        AND amount !~ '^0+(\.0+)?$'),
    state text NOT NULL CHECK (state IN ('open', 'settled')),
    voucher_number text NOT NULL DEFAULT ''
        CHECK (voucher_number = '' OR length(btrim(voucher_number)) > 0),
    recovery_payment text NOT NULL DEFAULT ''
        CHECK (recovery_payment = '' OR length(btrim(recovery_payment)) > 0),
    recorded_at timestamptz NOT NULL,
    settled_at timestamptz,
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    CHECK ((state = 'open' AND settled_at IS NULL)
        OR (state = 'settled' AND settled_at IS NOT NULL))
);

ALTER TABLE payments.till_shortage OWNER TO civiclevy_owner;
REVOKE ALL ON payments.till_shortage
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT, UPDATE ON payments.till_shortage TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.till_shortage;
DELETE FROM payments.till_session WHERE state IN ('closed_blind', 'reconciled');
ALTER TABLE payments.till_session
    DROP CONSTRAINT till_session_check1,
    DROP CONSTRAINT till_session_reconciled_by_check,
    DROP CONSTRAINT till_session_variance_check,
    DROP CONSTRAINT till_session_counted_cheques_check,
    DROP CONSTRAINT till_session_counted_cash_check,
    DROP CONSTRAINT till_session_state_check,
    DROP COLUMN reconciled_by,
    DROP COLUMN reconciled_at,
    DROP COLUMN closed_at,
    DROP COLUMN variance,
    DROP COLUMN counted_cheques,
    DROP COLUMN counted_cash,
    ADD CONSTRAINT till_session_state_check
        CHECK (state IN ('prepared', 'open', 'suspended')),
    ADD CONSTRAINT till_session_check1 CHECK (
        (state = 'prepared' AND cashier = '' AND opened_at IS NULL
            AND suspended_at IS NULL AND suspension_cause = '')
        OR (state = 'open' AND length(btrim(cashier)) > 0 AND opened_at IS NOT NULL
            AND suspended_at IS NULL AND suspension_cause = '')
        OR (state = 'suspended' AND length(btrim(cashier)) > 0 AND opened_at IS NOT NULL
            AND suspended_at IS NOT NULL AND length(btrim(suspension_cause)) > 0)
    );
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION payments.guard_till_session_transition() RETURNS trigger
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
