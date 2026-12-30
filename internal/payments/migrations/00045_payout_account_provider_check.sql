-- +goose Up
-- Extend payout account checks for confirmation-of-payee provider results.
-- Bank letters keep their digest requirements; provider checks record the
-- exact, close or none outcome and carry no evidence digest.
ALTER TABLE payments.payout_account_check
    DROP CONSTRAINT payout_account_check_method_check,
    DROP CONSTRAINT payout_account_check_evidence_sha256_check,
    ALTER COLUMN evidence_sha256 DROP NOT NULL,
    ADD COLUMN outcome text;

ALTER TABLE payments.payout_account_check
    ADD CONSTRAINT payout_account_check_outcome_check
        CHECK (outcome IS NULL OR outcome IN ('exact', 'close', 'none')),
    ADD CONSTRAINT payout_account_check_method_check
        CHECK (method IN ('bank_letter', 'provider_check')),
    ADD CONSTRAINT payout_account_check_evidence_sha256_check
        CHECK ((method = 'bank_letter' AND evidence_sha256 IS NOT NULL
                AND evidence_sha256 ~ '^[0-9a-f]{64}$')
            OR (method = 'provider_check' AND evidence_sha256 IS NULL)),
    ADD CONSTRAINT payout_account_check_provider_outcome_check
        CHECK ((method = 'provider_check') = (outcome IS NOT NULL));

-- +goose Down
DELETE FROM payments.payout_account_check WHERE method = 'provider_check';
ALTER TABLE payments.payout_account_check
    DROP CONSTRAINT payout_account_check_provider_outcome_check,
    DROP CONSTRAINT payout_account_check_evidence_sha256_check,
    DROP CONSTRAINT payout_account_check_method_check,
    DROP CONSTRAINT payout_account_check_outcome_check,
    DROP COLUMN outcome,
    ALTER COLUMN evidence_sha256 SET NOT NULL,
    ADD CONSTRAINT payout_account_check_method_check CHECK (method = 'bank_letter'),
    ADD CONSTRAINT payout_account_check_evidence_sha256_check
        CHECK (evidence_sha256 ~ '^[0-9a-f]{64}$');
