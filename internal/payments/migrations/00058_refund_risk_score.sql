-- +goose Up
-- A reserved refund claim is scored once against the pack's risk rules.
-- The score, lane and per-rule explanation are kept with the pack edition.
CREATE TABLE payments.risk_score (
    claim_reference text PRIMARY KEY REFERENCES payments.refund_claim(reference),
    score integer NOT NULL CHECK (score BETWEEN 0 AND 100),
    lane text NOT NULL CHECK (lane IN ('green', 'amber', 'red')),
    rules jsonb NOT NULL CHECK (jsonb_typeof(rules) = 'array'),
    assessed_on date NOT NULL,
    pack_version text NOT NULL CHECK (length(btrim(pack_version)) > 0),
    created_at timestamptz NOT NULL
);

ALTER TABLE payments.risk_score OWNER TO civiclevy_owner;
REVOKE ALL ON payments.risk_score FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.risk_score TO civiclevy_payments_runtime;
REVOKE UPDATE, DELETE, TRUNCATE ON payments.risk_score FROM civiclevy_payments_runtime;

-- Risk routing adds the lanes a reserved claim can move to. A verifying claim
-- may now await a risk decision without a held credit reference.
ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_state_check,
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN
        ('submitted', 'verifying', 'reserved', 'refused', 'pending_approval', 'approved')),
    DROP CONSTRAINT refund_claim_check,
    ADD COLUMN approved_by_system boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT refund_claim_approved_by_system_check CHECK (NOT approved_by_system OR state = 'approved');

DROP INDEX payments.refund_claim_open_taxpayer_idx;
CREATE UNIQUE INDEX refund_claim_open_taxpayer_idx ON payments.refund_claim(taxpayer)
    WHERE state IN ('submitted', 'verifying', 'reserved', 'pending_approval', 'approved');

GRANT UPDATE (approved_by_system) ON payments.refund_claim TO civiclevy_payments_runtime;

-- +goose Down
REVOKE UPDATE (approved_by_system) ON payments.refund_claim FROM civiclevy_payments_runtime;
DROP INDEX payments.refund_claim_open_taxpayer_idx;
CREATE UNIQUE INDEX refund_claim_open_taxpayer_idx ON payments.refund_claim(taxpayer)
    WHERE state IN ('submitted', 'verifying', 'reserved');
ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_approved_by_system_check,
    DROP COLUMN approved_by_system,
    DROP CONSTRAINT refund_claim_state_check,
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN ('submitted', 'verifying', 'reserved', 'refused')),
    ADD CONSTRAINT refund_claim_check CHECK (state != 'verifying' OR credit_reference IS NOT NULL);
DROP TABLE payments.risk_score;
