-- +goose Up
-- An officer may request a plan on behalf of the taxpayer. Such a request
-- records the SHA-256 digest of the evidence of the taxpayer's acceptance;
-- self-service requests leave it empty.
ALTER TABLE payments.plan
    ADD COLUMN acceptance_evidence_sha256 text NOT NULL DEFAULT '',
    ADD CONSTRAINT plan_acceptance_evidence_sha256_check CHECK (
        length(btrim(acceptance_evidence_sha256)) = 0
        OR acceptance_evidence_sha256 ~ '^[0-9a-f]{64}$'
    );

-- +goose Down
ALTER TABLE payments.plan
    DROP CONSTRAINT plan_acceptance_evidence_sha256_check,
    DROP COLUMN acceptance_evidence_sha256;
