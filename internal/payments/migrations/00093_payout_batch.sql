-- +goose Up
-- A treasury officer prepares a payout batch from queued refund claims. Each
-- claim gets one queued payout instruction for its residual. A claim may sit
-- in only one live batch at a time; withdrawing a prepared batch withdraws
-- its instructions so the claims can be selected again.
CREATE SEQUENCE payments.payout_batch_reference_seq;
ALTER SEQUENCE payments.payout_batch_reference_seq OWNER TO civiclevy_owner;

CREATE TABLE payments.payout_batch (
    reference           text        PRIMARY KEY
        DEFAULT ('PBT-' || nextval('payments.payout_batch_reference_seq')),
    state               text        NOT NULL CHECK (state IN ('prepared', 'withdrawn')),
    currency            text        NOT NULL CHECK (length(btrim(currency)) > 0),
    fractional_digits   integer     NOT NULL CHECK (fractional_digits >= 0),
    total_minor         bigint      NOT NULL CHECK (total_minor > 0),
    prepared_by         text        NOT NULL CHECK (length(btrim(prepared_by)) > 0),
    prepared_at         timestamptz NOT NULL,
    withdrawn_by        text        NOT NULL DEFAULT '',
    withdrawn_at        timestamptz,
    revision            integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    CONSTRAINT payout_batch_withdrawal_check CHECK (
        (state = 'prepared' AND withdrawn_by = '' AND withdrawn_at IS NULL)
        OR (state = 'withdrawn' AND length(btrim(withdrawn_by)) > 0 AND withdrawn_at IS NOT NULL)
    )
);

CREATE INDEX payout_batch_prepared_idx
    ON payments.payout_batch (prepared_at DESC, reference DESC);

CREATE TABLE payments.payout_instruction (
    batch_reference         text        NOT NULL REFERENCES payments.payout_batch (reference),
    line_number             integer     NOT NULL CHECK (line_number > 0),
    claim_reference         text        NOT NULL REFERENCES payments.refund_claim (reference),
    payout_account_reference text       NOT NULL REFERENCES payments.payout_account (reference),
    end_to_end_id           text        NOT NULL CHECK (length(btrim(end_to_end_id)) > 0),
    amount_minor            bigint      NOT NULL CHECK (amount_minor > 0),
    state                   text        NOT NULL CHECK (state IN ('queued', 'withdrawn')),
    created_at              timestamptz NOT NULL,
    PRIMARY KEY (batch_reference, line_number),
    UNIQUE (batch_reference, claim_reference)
);

CREATE UNIQUE INDEX payout_instruction_live_claim_idx
    ON payments.payout_instruction (claim_reference)
    WHERE state <> 'withdrawn';

CREATE INDEX payout_instruction_claim_idx
    ON payments.payout_instruction (claim_reference);

-- Direct writes cannot queue an instruction to an account that is not verified.
-- +goose StatementBegin
CREATE FUNCTION payments.guard_payout_instruction() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    account_state text;
BEGIN
    IF NEW.state = 'withdrawn' THEN
        RETURN NEW;
    END IF;
    SELECT state INTO account_state
      FROM payments.payout_account
     WHERE reference = NEW.payout_account_reference;
    IF account_state IS DISTINCT FROM 'verified' THEN
        RAISE EXCEPTION 'payout instruction requires a verified payout account'
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER payout_instruction_guard
    BEFORE INSERT OR UPDATE OF state, claim_reference, payout_account_reference
    ON payments.payout_instruction
    FOR EACH ROW EXECUTE FUNCTION payments.guard_payout_instruction();

ALTER TABLE payments.payout_batch OWNER TO civiclevy_owner;
ALTER TABLE payments.payout_instruction OWNER TO civiclevy_owner;
ALTER FUNCTION payments.guard_payout_instruction() OWNER TO civiclevy_owner;
REVOKE ALL ON payments.payout_batch, payments.payout_instruction
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
REVOKE ALL ON FUNCTION payments.guard_payout_instruction()
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
REVOKE ALL ON SEQUENCE payments.payout_batch_reference_seq
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;

GRANT SELECT, INSERT ON payments.payout_batch, payments.payout_instruction
    TO civiclevy_payments_runtime;
GRANT UPDATE (state, withdrawn_by, withdrawn_at, revision)
    ON payments.payout_batch TO civiclevy_payments_runtime;
GRANT UPDATE (state)
    ON payments.payout_instruction TO civiclevy_payments_runtime;
GRANT USAGE, SELECT ON SEQUENCE payments.payout_batch_reference_seq
    TO civiclevy_payments_runtime;
GRANT EXECUTE ON FUNCTION payments.guard_payout_instruction()
    TO civiclevy_payments_runtime;

-- +goose Down
DROP TRIGGER payout_instruction_guard ON payments.payout_instruction;
DROP FUNCTION payments.guard_payout_instruction();
DROP TABLE payments.payout_instruction;
DROP TABLE payments.payout_batch;
DROP SEQUENCE payments.payout_batch_reference_seq;
