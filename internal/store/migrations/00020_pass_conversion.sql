-- +goose Up
ALTER TABLE party_application
    DROP CONSTRAINT party_application_purpose_check,
    DROP CONSTRAINT party_application_prior_party_revision_check,
    ADD CONSTRAINT party_application_purpose_check
        CHECK (purpose IN ('full', 'light', 'profile_amendment', 'conversion')),
    ADD CONSTRAINT party_application_prior_party_revision_check CHECK (
        CASE WHEN purpose IN ('profile_amendment', 'conversion') THEN prior_party_revision >= 1
             ELSE prior_party_revision = 0 END),
    ADD CONSTRAINT conversion_owner_check CHECK (purpose <> 'conversion' OR
        (party_ref <> '' AND owner <> '' AND owner = maker AND source = 'self_service'));

ALTER TABLE taxpayer ADD CONSTRAINT taxpayer_party_reference UNIQUE (party, reference);
ALTER TABLE trading_pass ADD COLUMN successor text,
    ADD CONSTRAINT pass_successor FOREIGN KEY (party, successor) REFERENCES taxpayer(party, reference),
    ADD CONSTRAINT pass_converted_check CHECK ((state = 'converted') = (successor IS NOT NULL));

-- +goose Down
ALTER TABLE trading_pass DROP COLUMN successor;
ALTER TABLE taxpayer DROP CONSTRAINT taxpayer_party_reference;
ALTER TABLE party_application
    DROP CONSTRAINT conversion_owner_check,
    DROP CONSTRAINT party_application_purpose_check,
    DROP CONSTRAINT party_application_prior_party_revision_check,
    ADD CONSTRAINT party_application_purpose_check CHECK (purpose IN ('full', 'light', 'profile_amendment')),
    ADD CONSTRAINT party_application_prior_party_revision_check CHECK (
        CASE WHEN purpose = 'profile_amendment' THEN prior_party_revision >= 1
             ELSE prior_party_revision = 0 END);
