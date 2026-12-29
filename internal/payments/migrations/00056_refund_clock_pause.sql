-- +goose Up
-- Pauses that stop a refund claim's clock. A pause records its pack reason,
-- opening instant and optional closing instant. Rows are insert-only except
-- for the one-way closure of an open pause; a closed pause can never change.
CREATE TABLE payments.refund_clock_pause (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    claim_reference text NOT NULL REFERENCES payments.refund_claim(reference),
    reason text NOT NULL CHECK (length(btrim(reason)) > 0),
    opened_at timestamptz NOT NULL,
    closed_at timestamptz,
    CHECK (closed_at IS NULL OR closed_at >= opened_at)
);

CREATE UNIQUE INDEX refund_clock_pause_open_idx
    ON payments.refund_clock_pause (claim_reference, reason)
    WHERE closed_at IS NULL;
CREATE INDEX refund_clock_pause_claim_idx
    ON payments.refund_clock_pause (claim_reference, opened_at, id);
CREATE INDEX refund_clock_pause_open_scan_idx
    ON payments.refund_clock_pause (id)
    WHERE closed_at IS NULL;

-- +goose StatementBegin
CREATE FUNCTION payments.refund_clock_pause_immutable() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'refund_clock_pause rows cannot be deleted';
    END IF;
    IF OLD.closed_at IS NOT NULL THEN
        RAISE EXCEPTION 'a closed refund_clock_pause is immutable';
    END IF;
    IF NEW.closed_at IS NULL
       OR NEW.claim_reference IS DISTINCT FROM OLD.claim_reference
       OR NEW.reason IS DISTINCT FROM OLD.reason
       OR NEW.opened_at IS DISTINCT FROM OLD.opened_at THEN
        RAISE EXCEPTION 'a refund_clock_pause may only set closed_at once';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

ALTER FUNCTION payments.refund_clock_pause_immutable() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION payments.refund_clock_pause_immutable()
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT EXECUTE ON FUNCTION payments.refund_clock_pause_immutable()
    TO civiclevy_payments_runtime;

CREATE TRIGGER refund_clock_pause_immutable_trigger
    BEFORE UPDATE OR DELETE ON payments.refund_clock_pause
    FOR EACH ROW EXECUTE FUNCTION payments.refund_clock_pause_immutable();

ALTER TABLE payments.refund_clock_pause OWNER TO civiclevy_owner;
REVOKE ALL ON payments.refund_clock_pause FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.refund_clock_pause TO civiclevy_payments_runtime;
GRANT UPDATE (closed_at) ON payments.refund_clock_pause TO civiclevy_payments_runtime;
GRANT USAGE, SELECT ON SEQUENCE payments.refund_clock_pause_id_seq
    TO civiclevy_payments_runtime;

-- +goose Down
DROP TRIGGER refund_clock_pause_immutable_trigger ON payments.refund_clock_pause;
DROP FUNCTION payments.refund_clock_pause_immutable();
DROP TABLE payments.refund_clock_pause;
