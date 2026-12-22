-- +goose Up
CREATE TABLE refund_certificate_request (
    reference text PRIMARY KEY,
    accreditation text NOT NULL REFERENCES accreditation_exemption(reference),
    revision integer NOT NULL CHECK (revision > 0),
    valid_from date NOT NULL,
    valid_until date NOT NULL CHECK (valid_until >= valid_from),
    signatories text[] NOT NULL CHECK (cardinality(signatories) > 0),
    previous_serial text NOT NULL,
    maker text NOT NULL,
    proposed_at timestamptz NOT NULL,
    approved_by text CHECK (approved_by IS DISTINCT FROM maker),
    approved_at timestamptz,
    credential text UNIQUE REFERENCES issued_credential(reference),
    CHECK ((approved_by IS NULL) = (credential IS NULL)),
    CHECK ((approved_at IS NULL) = (credential IS NULL))
);

CREATE UNIQUE INDEX current_refund_certificate ON issued_credential (registration_reference)
    WHERE kind = 'vat_refund' AND status = 'valid';

-- +goose Down
DROP INDEX current_refund_certificate;
DROP TABLE refund_certificate_request;
