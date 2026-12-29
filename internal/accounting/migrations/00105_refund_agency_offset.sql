-- +goose Up
-- Agency offsets reduce a refund payable and credit the agency's payable.
CREATE TABLE accounting.refund_agency_offset (
    refund_reference text NOT NULL REFERENCES accounting.refund_payable(refund_reference),
    agency_claim_reference text NOT NULL CHECK (length(btrim(agency_claim_reference)) > 0),
    agency_code text NOT NULL CHECK (length(btrim(agency_code)) > 0),
    amount_minor bigint NOT NULL CHECK (amount_minor > 0),
    journal_id bigint NOT NULL UNIQUE REFERENCES accounting.ledger_journal(id),
    applied_at timestamptz NOT NULL,
    PRIMARY KEY (refund_reference, agency_claim_reference)
);

ALTER TABLE accounting.refund_agency_offset OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.refund_agency_offset FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.refund_agency_offset TO civiclevy_accounting_runtime;

-- A full offset leaves a zero payable until the refund is resolved.
ALTER TABLE accounting.refund_payable
    DROP CONSTRAINT refund_payable_amount_minor_check,
    ADD CONSTRAINT refund_payable_amount_minor_check CHECK (amount_minor >= 0),
    DROP CONSTRAINT refund_payable_check,
    ADD CONSTRAINT refund_payable_check
        CHECK (interest_minor >= 0 AND interest_minor <= amount_minor);

-- +goose Down
ALTER TABLE accounting.refund_payable
    DROP CONSTRAINT refund_payable_check,
    ADD CONSTRAINT refund_payable_check
        CHECK (interest_minor >= 0 AND interest_minor < amount_minor),
    DROP CONSTRAINT refund_payable_amount_minor_check,
    ADD CONSTRAINT refund_payable_amount_minor_check CHECK (amount_minor > 0);
DROP TABLE accounting.refund_agency_offset;
