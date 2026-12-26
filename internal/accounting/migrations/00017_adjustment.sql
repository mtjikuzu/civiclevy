-- +goose Up
ALTER TABLE accounting.ledger_journal
    ADD COLUMN reason_code text,
    ADD COLUMN evidence_sha256 text,
    ADD CONSTRAINT adjustment_evidence CHECK (
        (reason_code IS NULL AND evidence_sha256 IS NULL)
        OR (voucher_number IS NOT NULL AND reason_code IS NOT NULL AND btrim(reason_code) <> ''
            AND evidence_sha256 IS NOT NULL AND evidence_sha256 ~ '^[0-9A-Fa-f]{64}$')
    );

-- +goose Down
ALTER TABLE accounting.ledger_journal DROP CONSTRAINT adjustment_evidence,
    DROP COLUMN evidence_sha256, DROP COLUMN reason_code;
