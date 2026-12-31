-- +goose Up
-- A second treasury officer releases a prepared batch by signing its frozen
-- payment file, or cancels it before release. Release records the signature
-- and key id with the batch and commits one pending handoff record in the same
-- transaction. The channel is asked again until it confirms the message.
ALTER TABLE payments.payout_batch
    ADD COLUMN released_by text NOT NULL DEFAULT '',
    ADD COLUMN released_at timestamptz,
    ADD COLUMN signature text NOT NULL DEFAULT '',
    ADD COLUMN signing_key_id text NOT NULL DEFAULT '',
    ADD COLUMN cancelled_by text NOT NULL DEFAULT '',
    ADD COLUMN cancelled_at timestamptz;

ALTER TABLE payments.payout_batch
    DROP CONSTRAINT payout_batch_state_check,
    ADD CONSTRAINT payout_batch_state_check
        CHECK (state IN ('prepared', 'withdrawn', 'released', 'cancelled')),
    DROP CONSTRAINT payout_batch_withdrawal_check,
    ADD CONSTRAINT payout_batch_withdrawal_check CHECK (
        (state = 'withdrawn' AND length(btrim(withdrawn_by)) > 0 AND withdrawn_at IS NOT NULL)
        OR (state <> 'withdrawn' AND withdrawn_by = '' AND withdrawn_at IS NULL)
    ),
    ADD CONSTRAINT payout_batch_release_check CHECK (
        (state = 'released' AND length(btrim(released_by)) > 0 AND released_at IS NOT NULL
            AND length(btrim(signature)) > 0 AND length(btrim(signing_key_id)) > 0)
        OR (state <> 'released' AND released_by = '' AND released_at IS NULL
            AND signature = '' AND signing_key_id = '')
    ),
    ADD CONSTRAINT payout_batch_cancellation_check CHECK (
        (state = 'cancelled' AND length(btrim(cancelled_by)) > 0 AND cancelled_at IS NOT NULL)
        OR (state <> 'cancelled' AND cancelled_by = '' AND cancelled_at IS NULL)
    );

ALTER TABLE payments.payout_instruction
    DROP CONSTRAINT payout_instruction_state_check,
    ADD CONSTRAINT payout_instruction_state_check
        CHECK (state IN ('queued', 'withdrawn', 'sent'));

CREATE TABLE payments.payout_handoff (
    batch_reference text        PRIMARY KEY REFERENCES payments.payout_batch (reference),
    message_id      text        NOT NULL UNIQUE CHECK (length(btrim(message_id)) > 0),
    state           text        NOT NULL CHECK (state IN ('pending', 'confirmed')),
    attempts        integer     NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    last_error      text        NOT NULL DEFAULT '',
    last_attempt_at timestamptz,
    confirmed_at    timestamptz,
    created_at      timestamptz NOT NULL,
    CHECK ((state = 'pending' AND confirmed_at IS NULL)
        OR (state = 'confirmed' AND confirmed_at IS NOT NULL))
);

ALTER TABLE payments.payout_handoff OWNER TO civiclevy_owner;
GRANT UPDATE (state, withdrawn_by, withdrawn_at, revision,
    released_by, released_at, signature, signing_key_id,
    cancelled_by, cancelled_at)
    ON payments.payout_batch TO civiclevy_payments_runtime;
REVOKE ALL ON payments.payout_handoff
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.payout_handoff TO civiclevy_payments_runtime;
GRANT UPDATE (state, attempts, last_error, last_attempt_at, confirmed_at)
    ON payments.payout_handoff TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.payout_handoff;
ALTER TABLE payments.payout_instruction
    DROP CONSTRAINT payout_instruction_state_check,
    ADD CONSTRAINT payout_instruction_state_check
        CHECK (state IN ('queued', 'withdrawn'));
ALTER TABLE payments.payout_batch
    DROP CONSTRAINT payout_batch_state_check,
    DROP CONSTRAINT payout_batch_withdrawal_check,
    DROP CONSTRAINT payout_batch_release_check,
    DROP CONSTRAINT payout_batch_cancellation_check,
    DROP COLUMN released_by,
    DROP COLUMN released_at,
    DROP COLUMN signature,
    DROP COLUMN signing_key_id,
    DROP COLUMN cancelled_by,
    DROP COLUMN cancelled_at;
ALTER TABLE payments.payout_batch
    ADD CONSTRAINT payout_batch_state_check
        CHECK (state IN ('prepared', 'withdrawn')),
    ADD CONSTRAINT payout_batch_withdrawal_check CHECK (
        (state = 'prepared' AND withdrawn_by = '' AND withdrawn_at IS NULL)
        OR (state = 'withdrawn' AND length(btrim(withdrawn_by)) > 0 AND withdrawn_at IS NOT NULL)
    );
GRANT UPDATE (state, withdrawn_by, withdrawn_at, revision)
    ON payments.payout_batch TO civiclevy_payments_runtime;
