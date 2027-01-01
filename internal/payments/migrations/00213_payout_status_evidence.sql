-- +goose Up
-- Earlier digests have no recoverable group or transaction details.
ALTER TABLE payments.payout_status_file
    ADD COLUMN group_status text,
    ADD COLUMN file_bytes bytea,
    ADD CONSTRAINT payout_status_file_evidence CHECK (
        (group_status IS NULL AND file_bytes IS NULL)
        OR (group_status IS NOT NULL AND file_bytes IS NOT NULL
            AND encode(sha256(file_bytes), 'hex') = file_sha256)
    );

CREATE TABLE payments.payout_status_file_line (
    file_reference text NOT NULL REFERENCES payments.payout_status_file (reference),
    line_number integer NOT NULL CHECK (line_number > 0),
    end_to_end_id text NOT NULL,
    status text NOT NULL,
    reason text NOT NULL,
    amount_text text,
    amount_minor bigint,
    currency text,
    hold_reason text,
    PRIMARY KEY (file_reference, line_number)
);

CREATE INDEX payout_status_held_settlements
    ON payments.payout_status_file_line (end_to_end_id, file_reference)
    WHERE status = 'ACSC' AND hold_reason IS NOT NULL;

ALTER TABLE payments.payout_status_file_line OWNER TO civiclevy_owner;
REVOKE ALL ON payments.payout_status_file_line
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.payout_status_file_line TO civiclevy_payments_runtime;

-- An inexact return is an unmatched debit with no suspense payment.
ALTER TABLE payments.bank_line
    ADD COLUMN return_claim_reference text REFERENCES payments.refund_claim (reference),
    DROP CONSTRAINT bank_line_check2,
    ADD CONSTRAINT bank_line_direction CHECK (
        (amount_minor >= 0 AND outcome IN ('matched', 'unmatched'))
        OR (amount_minor < 0 AND outcome IN ('return', 'ignored'))
        OR (amount_minor < 0 AND outcome = 'unmatched' AND payment_reference IS NULL
            AND return_claim_reference IS NOT NULL)
    );

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT FROM payments.payout_status_file WHERE file_bytes IS NOT NULL)
        OR EXISTS (SELECT FROM payments.bank_line WHERE return_claim_reference IS NOT NULL) THEN
        RAISE EXCEPTION 'Reverting this migration would discard bank evidence';
    END IF;
END $$;
-- +goose StatementEnd
DROP TABLE payments.payout_status_file_line;
ALTER TABLE payments.payout_status_file
    DROP CONSTRAINT payout_status_file_evidence,
    DROP COLUMN file_bytes,
    DROP COLUMN group_status;
ALTER TABLE payments.bank_line DROP CONSTRAINT bank_line_direction;
ALTER TABLE payments.bank_line
    DROP COLUMN return_claim_reference,
    ADD CONSTRAINT bank_line_check2 CHECK ((outcome IN ('return', 'ignored')) = (amount_minor < 0));
