-- +goose Up
-- One row per claim and local day records the cumulative delay instructions
-- Payments has sent to Accounting for that refund claim.
CREATE TABLE payments.refund_interest_notice (
    claim_reference text NOT NULL REFERENCES payments.refund_claim(reference),
    notice_day date NOT NULL,
    days integer NOT NULL CHECK (days > 0),
    instruction_id bigint NOT NULL REFERENCES payments.instruction(id),
    recorded_at timestamptz NOT NULL,
    PRIMARY KEY (claim_reference, notice_day)
);

ALTER TABLE payments.refund_interest_notice OWNER TO civiclevy_owner;
REVOKE ALL ON payments.refund_interest_notice FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.refund_interest_notice TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.refund_interest_notice;
