-- +goose Up
CREATE TABLE payments.refund_claim (
    reference                 text PRIMARY KEY CHECK (length(btrim(reference)) > 0),
    taxpayer                  text NOT NULL CHECK (length(btrim(taxpayer)) > 0),
    account_reference         text NOT NULL CHECK (length(btrim(account_reference)) > 0),
    tax_type                  text NOT NULL CHECK (length(btrim(tax_type)) > 0),
    payout_account_reference  text NOT NULL REFERENCES payments.payout_account(reference),
    amount_minor              bigint NOT NULL CHECK (amount_minor > 0),
    currency                  text NOT NULL CHECK (length(btrim(currency)) > 0),
    fractional_digits         integer NOT NULL CHECK (fractional_digits >= 0),
    intake                    text NOT NULL CHECK (intake IN ('claim', 'assessment', 'deregistration')),
    state                     text NOT NULL CHECK (state IN ('submitted', 'verifying')),
    credit_reference          text CHECK (length(btrim(credit_reference)) > 0),
    refund_reference          text CHECK (length(btrim(refund_reference)) > 0),
    case_reference            text CHECK (length(btrim(case_reference)) > 0),
    registration_reference    text CHECK (length(btrim(registration_reference)) > 0),
    requested_by              text NOT NULL CHECK (length(btrim(requested_by)) > 0),
    created_at                timestamptz NOT NULL,
    pack_version              text NOT NULL CHECK (length(btrim(pack_version)) > 0),
    revision                  integer NOT NULL DEFAULT 1 CHECK (revision >= 1),
    CHECK (state != 'verifying' OR credit_reference IS NOT NULL),
    CHECK (intake != 'deregistration' OR
           (case_reference IS NOT NULL AND refund_reference IS NOT NULL AND registration_reference IS NOT NULL))
);

CREATE UNIQUE INDEX refund_claim_open_taxpayer_idx ON payments.refund_claim(taxpayer)
    WHERE state IN ('submitted', 'verifying');
CREATE UNIQUE INDEX refund_claim_closure_idx ON payments.refund_claim(case_reference, tax_type)
    WHERE intake = 'deregistration';

ALTER TABLE payments.refund_claim OWNER TO civiclevy_owner;
REVOKE ALL ON payments.refund_claim FROM PUBLIC, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.refund_claim TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.refund_claim;
