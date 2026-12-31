-- +goose Up
-- Unmatched credits become cleared payments with no target, so a bank line can
-- link to its payment even when it stays unmatched. Keep the remittance text
-- that produced the line so the queue can suggest likely orders and taxpayers.
ALTER TABLE payments.bank_line
    ADD COLUMN reference_text text NOT NULL DEFAULT '',
    ADD COLUMN creditor_reference text NOT NULL DEFAULT '',
    DROP CONSTRAINT bank_line_check,
    ADD CONSTRAINT bank_line_payment_reference_check CHECK (
        (outcome = 'matched' AND payment_reference IS NOT NULL)
        OR (outcome = 'unmatched')
        OR (outcome IN ('return', 'ignored') AND payment_reference IS NULL)
    );

CREATE INDEX bank_line_unmatched_queue_idx
    ON payments.bank_line (value_on, bank_account, ledger_line_id)
    WHERE outcome = 'unmatched' AND payment_reference IS NOT NULL;

-- +goose Down
DROP INDEX payments.bank_line_unmatched_queue_idx;
UPDATE payments.bank_line SET payment_reference = NULL WHERE outcome = 'unmatched';
ALTER TABLE payments.bank_line
    DROP CONSTRAINT bank_line_payment_reference_check,
    ADD CONSTRAINT bank_line_check CHECK ((outcome = 'matched') = (payment_reference IS NOT NULL)),
    DROP COLUMN creditor_reference,
    DROP COLUMN reference_text;
