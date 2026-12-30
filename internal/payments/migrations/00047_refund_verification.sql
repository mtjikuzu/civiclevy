-- +goose Up
-- A filing flag can arrive before either the posting or the claim. Keep a
-- stable public reference while the ledger credit is still unknown.
CREATE SEQUENCE payments.refund_verification_seq;
ALTER SEQUENCE payments.refund_verification_seq OWNER TO civiclevy_owner;
GRANT USAGE ON SEQUENCE payments.refund_verification_seq TO civiclevy_payments_runtime;

ALTER TABLE payments.refund_verification
    DROP CONSTRAINT refund_verification_pkey,
    DROP CONSTRAINT refund_verification_state_check,
    DROP CONSTRAINT refund_verification_check,
    ALTER COLUMN claim_reference DROP NOT NULL,
    ADD COLUMN reference text NOT NULL DEFAULT ('RFV-' || nextval('payments.refund_verification_seq')),
    ADD COLUMN return_reference text CHECK (length(btrim(return_reference)) > 0),
    ADD COLUMN version integer CHECK (version > 0),
    ADD COLUMN flagged_amount text CHECK (length(btrim(flagged_amount)) > 0),
    ADD COLUMN flag_event_id text UNIQUE CHECK (length(btrim(flag_event_id)) > 0),
    ADD COLUMN decision text CHECK (decision IN ('release', 'decline')),
    ADD COLUMN maker text CHECK (length(btrim(maker)) > 0),
    ADD COLUMN approved_by text CHECK (length(btrim(approved_by)) > 0),
    ADD COLUMN evidence_sha256 text CHECK (evidence_sha256 ~ '^[0-9a-f]{64}$'),
    ADD COLUMN pause_reason text CHECK (pause_reason = 'filing_hold'),
    ADD COLUMN paused_at timestamptz,
    ADD COLUMN resumed_at timestamptz;

UPDATE payments.refund_verification
SET paused_at = opened_at, pause_reason = 'filing_hold', resumed_at = released_at
WHERE claim_reference IS NOT NULL;

ALTER TABLE payments.refund_verification
    ALTER COLUMN credit_reference DROP NOT NULL,
    ADD PRIMARY KEY (reference),
    ADD UNIQUE (credit_reference),
    ADD CHECK (revision > 0),
    ADD CHECK ((return_reference IS NULL) = (version IS NULL)),
    ADD CHECK (credit_reference IS NOT NULL OR return_reference IS NOT NULL),
    ADD CHECK (state IN ('awaiting_credit', 'open', 'pending_approval', 'releasing', 'released', 'declined')),
    ADD CHECK (state != 'awaiting_credit' OR credit_reference IS NULL),
    ADD CHECK (credit_reference IS NOT NULL OR state IN ('awaiting_credit', 'pending_approval', 'declined')),
    ADD CHECK ((state = 'released') = (released_at IS NOT NULL)),
    ADD CHECK ((maker IS NULL) = (decision IS NULL) AND (maker IS NULL) = (evidence_sha256 IS NULL)),
    ADD CHECK (approved_by IS NULL OR (maker IS NOT NULL AND approved_by IS DISTINCT FROM maker)),
    ADD CHECK (state != 'pending_approval' OR (maker IS NOT NULL AND approved_by IS NULL)),
    ADD CHECK (state != 'releasing' OR (approved_by IS NOT NULL AND decision = 'release' AND credit_reference IS NOT NULL)),
    ADD CHECK (state != 'declined' OR (approved_by IS NOT NULL AND decision = 'decline')),
    ADD CHECK ((paused_at IS NULL) = (claim_reference IS NULL) AND (paused_at IS NULL) = (pause_reason IS NULL)),
    ADD CHECK (resumed_at IS NULL OR (paused_at IS NOT NULL AND resumed_at >= paused_at));

-- Restoring the same version produces a different credit and a new hold.
CREATE UNIQUE INDEX refund_verification_unposted ON payments.refund_verification(return_reference, version)
    WHERE credit_reference IS NULL;
CREATE UNIQUE INDEX refund_verification_waiting_claim ON payments.refund_verification(claim_reference)
    WHERE claim_reference IS NOT NULL AND resumed_at IS NULL;
CREATE INDEX refund_verification_resolution ON payments.refund_verification(reference)
    WHERE credit_reference IS NULL;
GRANT UPDATE (credit_reference, claim_reference, refusal_event_id, decision, maker, evidence_sha256,
              approved_by, pause_reason, paused_at, resumed_at, flag_event_id, flagged_amount,
              return_reference, version)
    ON payments.refund_verification TO civiclevy_payments_runtime;

-- +goose Down
-- Refuse a downgrade while reviews have no representation in the older schema.
ALTER TABLE payments.refund_verification
    DROP CONSTRAINT refund_verification_pkey,
    DROP CONSTRAINT refund_verification_credit_reference_key,
    DROP COLUMN reference, DROP COLUMN return_reference, DROP COLUMN version,
    DROP COLUMN flagged_amount, DROP COLUMN flag_event_id, DROP COLUMN decision,
    DROP COLUMN maker, DROP COLUMN approved_by, DROP COLUMN evidence_sha256,
    DROP COLUMN pause_reason, DROP COLUMN paused_at, DROP COLUMN resumed_at,
    ALTER COLUMN claim_reference SET NOT NULL,
    ADD PRIMARY KEY (credit_reference),
    ADD CONSTRAINT refund_verification_state_check CHECK (state IN ('open', 'released')),
    ADD CONSTRAINT refund_verification_check CHECK ((state = 'open' AND released_at IS NULL AND revision = 1)
        OR (state = 'released' AND released_at IS NOT NULL AND revision = 2));
DROP SEQUENCE payments.refund_verification_seq;
