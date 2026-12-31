-- +goose Up
-- A bank status report answers a released payout batch. The batch advances
-- through accepted to part_settled or settled, its instructions settle and a
-- settled claim becomes paid after the ledger confirms the payout. Every
-- accepted status file is stored once by its digest, including older reports
-- that change nothing.
ALTER TABLE payments.payout_batch
    DROP CONSTRAINT payout_batch_state_check,
    DROP CONSTRAINT payout_batch_release_check,
    ADD CONSTRAINT payout_batch_state_check
        CHECK (state IN ('prepared', 'withdrawn', 'released', 'cancelled',
                         'accepted', 'part_settled', 'settled')),
    ADD CONSTRAINT payout_batch_release_check CHECK (
        (state IN ('released', 'accepted', 'part_settled', 'settled')
            AND length(btrim(released_by)) > 0 AND released_at IS NOT NULL
            AND length(btrim(signature)) > 0 AND length(btrim(signing_key_id)) > 0)
        OR (state NOT IN ('released', 'accepted', 'part_settled', 'settled')
            AND released_by = '' AND released_at IS NULL
            AND signature = '' AND signing_key_id = '')
    );

ALTER TABLE payments.payout_instruction
    DROP CONSTRAINT payout_instruction_state_check,
    ADD CONSTRAINT payout_instruction_state_check
        CHECK (state IN ('queued', 'withdrawn', 'sent', 'settled'));

ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_state_check,
    DROP CONSTRAINT refund_claim_approved_by_system_check,
    DROP CONSTRAINT refund_claim_settlement_check,
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN
        ('submitted', 'verifying', 'reserved', 'refused', 'pending_approval', 'reducing', 'approved',
         'withdrawn', 'rejected', 'settled_by_set_off', 'awaiting_funding', 'offsetting', 'queued', 'paid')
        OR (state = 'carried_forward' AND intake = 'assessment')),
    ADD CONSTRAINT refund_claim_approved_by_system_check CHECK (
        NOT approved_by_system OR state IN ('approved', 'settled_by_set_off', 'awaiting_funding', 'offsetting', 'queued', 'paid')),
    ADD CONSTRAINT refund_claim_settlement_check CHECK (
        (voucher_number IS NOT NULL) = (net_residual_minor IS NOT NULL)
        AND (state IN ('settled_by_set_off', 'awaiting_funding', 'offsetting', 'queued', 'paid')) = (net_residual_minor IS NOT NULL)
        AND (state = 'settled_by_set_off') = (net_residual_minor IS NOT DISTINCT FROM 0));

CREATE SEQUENCE payments.payout_status_file_reference_seq;
ALTER SEQUENCE payments.payout_status_file_reference_seq OWNER TO civiclevy_owner;

CREATE TABLE payments.payout_status_file (
    reference           text        PRIMARY KEY
        DEFAULT ('PSF-' || nextval('payments.payout_status_file_reference_seq')),
    message_id          text        NOT NULL CHECK (length(btrim(message_id)) > 0),
    original_message_id text        NOT NULL CHECK (length(btrim(original_message_id)) > 0),
    batch_reference     text        NOT NULL REFERENCES payments.payout_batch (reference),
    file_sha256         text        NOT NULL CHECK (file_sha256 ~ '^[0-9a-f]{64}$'),
    created_at          timestamptz NOT NULL,
    loaded_at           timestamptz NOT NULL,
    loaded_by           text        NOT NULL CHECK (length(btrim(loaded_by)) > 0),
    applied             boolean     NOT NULL,
    revision            integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    CONSTRAINT payout_status_file_digest_key UNIQUE (file_sha256)
);

CREATE INDEX payout_status_file_batch_idx
    ON payments.payout_status_file (batch_reference, created_at DESC);

ALTER TABLE payments.payout_status_file OWNER TO civiclevy_owner;
REVOKE ALL ON payments.payout_status_file
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
REVOKE ALL ON SEQUENCE payments.payout_status_file_reference_seq
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.payout_status_file TO civiclevy_payments_runtime;
GRANT USAGE, SELECT ON SEQUENCE payments.payout_status_file_reference_seq
    TO civiclevy_payments_runtime;

-- +goose Down
UPDATE payments.refund_claim SET state = 'queued' WHERE state = 'paid';
ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_settlement_check,
    DROP CONSTRAINT refund_claim_approved_by_system_check,
    DROP CONSTRAINT refund_claim_state_check,
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN
        ('submitted', 'verifying', 'reserved', 'refused', 'pending_approval', 'reducing', 'approved',
         'withdrawn', 'rejected', 'settled_by_set_off', 'awaiting_funding', 'offsetting', 'queued')
        OR (state = 'carried_forward' AND intake = 'assessment')),
    ADD CONSTRAINT refund_claim_approved_by_system_check CHECK (
        NOT approved_by_system OR state IN ('approved', 'settled_by_set_off', 'awaiting_funding', 'offsetting', 'queued')),
    ADD CONSTRAINT refund_claim_settlement_check CHECK (
        (voucher_number IS NOT NULL) = (net_residual_minor IS NOT NULL)
        AND (state IN ('settled_by_set_off', 'awaiting_funding', 'offsetting', 'queued')) = (net_residual_minor IS NOT NULL)
        AND (state = 'settled_by_set_off') = (net_residual_minor IS NOT DISTINCT FROM 0));

UPDATE payments.payout_instruction SET state = 'sent' WHERE state = 'settled';
ALTER TABLE payments.payout_instruction
    DROP CONSTRAINT payout_instruction_state_check,
    ADD CONSTRAINT payout_instruction_state_check
        CHECK (state IN ('queued', 'withdrawn', 'sent'));

UPDATE payments.payout_batch
    SET state = 'released'
    WHERE state IN ('accepted', 'part_settled', 'settled');
ALTER TABLE payments.payout_batch
    DROP CONSTRAINT payout_batch_state_check,
    DROP CONSTRAINT payout_batch_release_check,
    ADD CONSTRAINT payout_batch_state_check
        CHECK (state IN ('prepared', 'withdrawn', 'released', 'cancelled')),
    ADD CONSTRAINT payout_batch_release_check CHECK (
        (state = 'released' AND length(btrim(released_by)) > 0 AND released_at IS NOT NULL
            AND length(btrim(signature)) > 0 AND length(btrim(signing_key_id)) > 0)
        OR (state <> 'released' AND released_by = '' AND released_at IS NULL
            AND signature = '' AND signing_key_id = '')
    );

DROP TABLE payments.payout_status_file;
DROP SEQUENCE payments.payout_status_file_reference_seq;
