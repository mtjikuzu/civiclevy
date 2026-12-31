-- +goose Up
-- A micro-deposit verification challenge stores only the keyed hash of its
-- one-time code. The code travels in the remittance text of a pending payout
-- instruction that joins the next prepared payout batch. Wrong codes count
-- against the pack's verification attempt limit and the challenge expires
-- after the pack's configured days.
ALTER TABLE payments.payout_account_check
    DROP CONSTRAINT payout_account_check_method_check,
    DROP CONSTRAINT payout_account_check_evidence_sha256_check,
    ADD COLUMN code_hash text,
    ADD COLUMN amount_minor bigint,
    ADD COLUMN expires_on date,
    ADD COLUMN code_attempts integer NOT NULL DEFAULT 0 CHECK (code_attempts >= 0);

ALTER TABLE payments.payout_account_check
    ADD CONSTRAINT payout_account_check_method_check
        CHECK (method IN ('bank_letter', 'provider_check', 'micro_deposit')),
    ADD CONSTRAINT payout_account_check_evidence_sha256_check
        CHECK ((method = 'bank_letter' AND evidence_sha256 IS NOT NULL
                AND evidence_sha256 ~ '^[0-9a-f]{64}$')
            OR (method = 'provider_check' AND evidence_sha256 IS NULL)
            OR (method = 'micro_deposit' AND evidence_sha256 IS NULL)),
    ADD CONSTRAINT payout_account_check_micro_fields_check CHECK (
        (method = 'micro_deposit'
            AND code_hash IS NOT NULL AND code_hash ~ '^[0-9a-f]{64}$'
            AND amount_minor IS NOT NULL AND amount_minor > 0
            AND expires_on IS NOT NULL)
        OR (method <> 'micro_deposit'
            AND code_hash IS NULL AND amount_minor IS NULL
            AND expires_on IS NULL AND code_attempts = 0)
    );

GRANT UPDATE (code_attempts)
    ON payments.payout_account_check TO civiclevy_payments_runtime;

CREATE TABLE payments.payout_verification_deposit (
    reference       text        PRIMARY KEY
        REFERENCES payments.payout_account_check (reference)
        CHECK (length(btrim(reference)) > 0),
    account         text        NOT NULL REFERENCES payments.payout_account (reference),
    amount_minor    bigint      NOT NULL CHECK (amount_minor > 0),
    remittance_text text        NOT NULL CHECK (length(btrim(remittance_text)) > 0),
    created_at      timestamptz NOT NULL
);

CREATE INDEX payout_verification_deposit_account_idx
    ON payments.payout_verification_deposit (account, created_at);

ALTER TABLE payments.payout_verification_deposit OWNER TO civiclevy_owner;
REVOKE ALL ON payments.payout_verification_deposit
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.payout_verification_deposit
    TO civiclevy_payments_runtime;

ALTER TABLE payments.payout_instruction
    ADD COLUMN verification_deposit_reference text
        REFERENCES payments.payout_verification_deposit (reference);

ALTER TABLE payments.payout_instruction
    DROP CONSTRAINT payout_instruction_one_claim,
    ADD CONSTRAINT payout_instruction_one_claim CHECK (
        (claim_reference IS NOT NULL)::integer
        + (tourist_claim_reference IS NOT NULL)::integer
        + (operator_reimbursement_reference IS NOT NULL)::integer
        + (verification_deposit_reference IS NOT NULL)::integer = 1
    );

CREATE UNIQUE INDEX payout_instruction_live_deposit_idx
    ON payments.payout_instruction (verification_deposit_reference)
    WHERE state <> 'withdrawn' AND verification_deposit_reference IS NOT NULL;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION payments.guard_payout_instruction() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    account_state text;
BEGIN
    IF NEW.state = 'withdrawn' THEN
        RETURN NEW;
    END IF;
    IF NEW.verification_deposit_reference IS NOT NULL THEN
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

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION payments.guard_payout_instruction() RETURNS trigger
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

DROP INDEX payments.payout_instruction_live_deposit_idx;
ALTER TABLE payments.payout_instruction
    DROP CONSTRAINT payout_instruction_one_claim,
    DROP COLUMN verification_deposit_reference,
    ADD CONSTRAINT payout_instruction_one_claim CHECK (
        (claim_reference IS NOT NULL)::integer
        + (tourist_claim_reference IS NOT NULL)::integer
        + (operator_reimbursement_reference IS NOT NULL)::integer = 1
    );

DROP TABLE payments.payout_verification_deposit;

DELETE FROM payments.payout_account_check WHERE method = 'micro_deposit';
ALTER TABLE payments.payout_account_check
    DROP CONSTRAINT payout_account_check_micro_fields_check,
    DROP CONSTRAINT payout_account_check_evidence_sha256_check,
    DROP CONSTRAINT payout_account_check_method_check,
    DROP COLUMN code_attempts,
    DROP COLUMN expires_on,
    DROP COLUMN amount_minor,
    DROP COLUMN code_hash,
    ADD CONSTRAINT payout_account_check_method_check
        CHECK (method IN ('bank_letter', 'provider_check')),
    ADD CONSTRAINT payout_account_check_evidence_sha256_check
        CHECK ((method = 'bank_letter' AND evidence_sha256 IS NOT NULL
                AND evidence_sha256 ~ '^[0-9a-f]{64}$')
            OR (method = 'provider_check' AND evidence_sha256 IS NULL));
