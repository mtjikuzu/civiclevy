-- +goose Up
CREATE SEQUENCE payments.refund_claim_reference_seq;
ALTER SEQUENCE payments.refund_claim_reference_seq OWNER TO civiclevy_owner;
GRANT USAGE ON SEQUENCE payments.refund_claim_reference_seq TO civiclevy_payments_runtime;

ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_state_check,
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN ('submitted', 'verifying', 'reserved', 'refused')),
    ADD COLUMN refusal_reason text CHECK (length(btrim(refusal_reason)) > 0),
    ADD COLUMN journal_lock_request text CHECK (length(btrim(journal_lock_request)) > 0),
    ADD CHECK ((state = 'refused') = (refusal_reason IS NOT NULL)),
    ADD CHECK (journal_lock_request IS NULL OR refusal_reason IS NOT DISTINCT FROM 'journal_lock_active');
DROP INDEX payments.refund_claim_open_taxpayer_idx;
CREATE UNIQUE INDEX refund_claim_open_taxpayer_idx ON payments.refund_claim(taxpayer)
    WHERE state IN ('submitted', 'verifying', 'reserved');
GRANT UPDATE (state, credit_reference, revision, refusal_reason, journal_lock_request)
    ON payments.refund_claim TO civiclevy_payments_runtime;

-- Each submission records the instruction that owns its answer. A release
-- can start another attempt for the same claim after a hold refusal.
CREATE TABLE payments.refund_reservation (
    claim_reference text NOT NULL REFERENCES payments.refund_claim(reference),
    claim_revision integer NOT NULL CHECK (claim_revision > 0),
    instruction_id bigint NOT NULL UNIQUE REFERENCES payments.instruction(id),
    requested_at timestamptz NOT NULL,
    PRIMARY KEY (claim_reference, claim_revision)
);

CREATE TABLE payments.refund_verification (
    credit_reference text PRIMARY KEY CHECK (length(btrim(credit_reference)) > 0),
    claim_reference text NOT NULL REFERENCES payments.refund_claim(reference),
    state text NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'released')),
    opened_at timestamptz NOT NULL,
    released_at timestamptz,
    refusal_event_id text UNIQUE CHECK (length(btrim(refusal_event_id)) > 0),
    revision integer NOT NULL DEFAULT 1,
    CHECK ((state = 'open' AND released_at IS NULL AND revision = 1)
        OR (state = 'released' AND released_at IS NOT NULL AND revision = 2))
);

ALTER TABLE payments.refund_reservation OWNER TO civiclevy_owner;
ALTER TABLE payments.refund_verification OWNER TO civiclevy_owner;
REVOKE ALL ON payments.refund_reservation, payments.refund_verification FROM PUBLIC;
GRANT SELECT, INSERT ON payments.refund_reservation, payments.refund_verification TO civiclevy_payments_runtime;
GRANT UPDATE (state, released_at, revision) ON payments.refund_verification TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.refund_verification;
DROP TABLE payments.refund_reservation;
REVOKE UPDATE (state, credit_reference, revision, refusal_reason, journal_lock_request)
    ON payments.refund_claim FROM civiclevy_payments_runtime;
DROP INDEX payments.refund_claim_open_taxpayer_idx;
CREATE UNIQUE INDEX refund_claim_open_taxpayer_idx ON payments.refund_claim(taxpayer)
    WHERE state IN ('submitted', 'verifying');
ALTER TABLE payments.refund_claim
    DROP COLUMN journal_lock_request,
    DROP COLUMN refusal_reason,
    DROP CONSTRAINT refund_claim_state_check,
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN ('submitted', 'verifying'));
DROP SEQUENCE payments.refund_claim_reference_seq;
