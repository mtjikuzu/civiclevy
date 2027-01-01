-- +goose Up
-- Validate destinations at preparation and send. A bank outcome on the
-- unchanged, signed instruction must survive later account changes.
DROP TRIGGER payout_instruction_guard ON payments.payout_instruction;
CREATE TRIGGER payout_instruction_guard BEFORE INSERT ON payments.payout_instruction
    FOR EACH ROW EXECUTE FUNCTION payments.guard_payout_instruction();
CREATE TRIGGER payout_instruction_update_guard BEFORE UPDATE ON payments.payout_instruction
    FOR EACH ROW WHEN (
        NEW.state IN ('queued','sent') OR
        NEW.payout_account_reference IS DISTINCT FROM OLD.payout_account_reference OR
        NEW.claim_reference IS DISTINCT FROM OLD.claim_reference OR
        NEW.tourist_claim_reference IS DISTINCT FROM OLD.tourist_claim_reference OR
        NEW.operator_reimbursement_reference IS DISTINCT FROM OLD.operator_reimbursement_reference OR
        NEW.verification_deposit_reference IS DISTINCT FROM OLD.verification_deposit_reference
    ) EXECUTE FUNCTION payments.guard_payout_instruction();

-- Keep attempts and the frozen files they belong to. Only a fresh payout
-- request can reserve the claim again after a return.
ALTER TABLE payments.tourist_claim ADD COLUMN payout_attempt integer NOT NULL DEFAULT 1 CHECK (payout_attempt > 0);
GRANT UPDATE (payout_attempt) ON payments.tourist_claim TO civiclevy_payments_runtime;
ALTER TABLE payments.tourist_payout
    DROP CONSTRAINT tourist_payout_pkey,
    ADD COLUMN attempt integer NOT NULL DEFAULT 1 CHECK (attempt > 0),
    ADD COLUMN returned_at timestamptz,
    ADD COLUMN reversal_reference text,
    ADD PRIMARY KEY (claim, attempt);
GRANT UPDATE (returned_at,reversal_reference) ON payments.tourist_payout TO civiclevy_payments_runtime;
CREATE UNIQUE INDEX tourist_payout_live_idx ON payments.tourist_payout (claim) WHERE returned_at IS NULL;
DROP INDEX payments.payout_instruction_live_tourist_claim_idx;
CREATE UNIQUE INDEX payout_instruction_live_tourist_claim_idx
    ON payments.payout_instruction (tourist_claim_reference)
    WHERE state IN ('queued','sent','settled') AND tourist_claim_reference IS NOT NULL;

-- Preserve the lines of a cancelled reimbursement without keeping a
-- reservation. Only unsigned, withdrawn instructions qualify.
ALTER TABLE payments.operator_reimbursement
    DROP CONSTRAINT operator_reimbursement_state_check,
    ADD CONSTRAINT operator_reimbursement_state_check CHECK (state IN ('pending','confirmed','cancelled'));
ALTER TABLE payments.operator_reimbursement_claim
    DROP CONSTRAINT operator_reimbursement_claim_claim_key,
    ADD COLUMN released boolean NOT NULL DEFAULT false;
GRANT UPDATE (released) ON payments.operator_reimbursement_claim TO civiclevy_payments_runtime;
CREATE UNIQUE INDEX operator_reimbursement_reserved_idx ON payments.operator_reimbursement_claim (claim)
    WHERE NOT released;
UPDATE payments.operator_reimbursement r SET state='cancelled', revision=revision+1
 WHERE state='pending' AND EXISTS (
    SELECT FROM payments.payout_instruction i JOIN payments.payout_batch b ON b.reference=i.batch_reference
    WHERE i.operator_reimbursement_reference=r.reference AND i.state='withdrawn'
      AND b.state IN ('cancelled','withdrawn') AND b.released_at IS NULL
 ) AND NOT EXISTS (
    SELECT FROM payments.payout_instruction i
    WHERE i.operator_reimbursement_reference=r.reference AND i.state<>'withdrawn'
 );
UPDATE payments.operator_reimbursement_claim c SET released=true
 FROM payments.operator_reimbursement r WHERE c.reimbursement=r.reference AND r.state='cancelled';

-- +goose Down
-- The old uniqueness constraints deliberately prevent a lossy downgrade
-- after a retry has been recorded.
ALTER TABLE payments.operator_reimbursement_claim ADD UNIQUE (claim), DROP COLUMN released;
UPDATE payments.operator_reimbursement SET state='pending' WHERE state='cancelled';
ALTER TABLE payments.operator_reimbursement
    DROP CONSTRAINT operator_reimbursement_state_check,
    ADD CONSTRAINT operator_reimbursement_state_check CHECK (state IN ('pending','confirmed'));
DROP INDEX payments.payout_instruction_live_tourist_claim_idx;
CREATE UNIQUE INDEX payout_instruction_live_tourist_claim_idx
    ON payments.payout_instruction (tourist_claim_reference)
    WHERE state <> 'withdrawn' AND tourist_claim_reference IS NOT NULL;
ALTER TABLE payments.tourist_payout DROP CONSTRAINT tourist_payout_pkey,
    DROP COLUMN attempt, DROP COLUMN returned_at, DROP COLUMN reversal_reference, ADD PRIMARY KEY (claim);
ALTER TABLE payments.tourist_claim DROP COLUMN payout_attempt;
DROP TRIGGER payout_instruction_update_guard ON payments.payout_instruction;
DROP TRIGGER payout_instruction_guard ON payments.payout_instruction;
CREATE TRIGGER payout_instruction_guard
    BEFORE INSERT OR UPDATE OF state, claim_reference, payout_account_reference
    ON payments.payout_instruction FOR EACH ROW EXECUTE FUNCTION payments.guard_payout_instruction();
