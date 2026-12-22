-- +goose Up
-- Only a step-up by the granting taxpayer can populate this reference.
ALTER TABLE representative_mandate ADD COLUMN bank_signature_reference text NOT NULL DEFAULT '';

CREATE TABLE walk_in_bank_capture (
    application text PRIMARY KEY REFERENCES party_application(reference),
    mandate text NOT NULL REFERENCES representative_mandate(reference),
    representative text NOT NULL REFERENCES representative_agent(reference)
);

-- The pack sets the minimum counts. Retain nonempty evidence at rest.
ALTER TABLE walk_in_authority
    DROP CONSTRAINT walk_in_authority_identity_evidence_references_check,
    ADD CHECK (cardinality(identity_evidence_references) > 0);

-- +goose Down
ALTER TABLE walk_in_authority
    DROP CONSTRAINT walk_in_authority_identity_evidence_references_check,
    ADD CHECK (cardinality(identity_evidence_references) >= 2);
DROP TABLE walk_in_bank_capture;
ALTER TABLE representative_mandate DROP COLUMN bank_signature_reference;
