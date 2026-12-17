-- +goose Up
ALTER TABLE party_application DROP CONSTRAINT IF EXISTS party_application_purpose_check;
ALTER TABLE party_application
    ADD CONSTRAINT party_application_purpose_check
    CHECK (purpose IN ('full', 'light', 'profile_amendment'));

ALTER TABLE party_application
    ADD COLUMN prior_party_revision integer NOT NULL DEFAULT 0;

ALTER TABLE party_application
    ADD CONSTRAINT party_application_prior_party_revision_check
    CHECK (
        (purpose = 'profile_amendment' AND prior_party_revision >= 1)
        OR
        (purpose <> 'profile_amendment' AND prior_party_revision = 0)
    );

ALTER TABLE party_application
    ADD CONSTRAINT party_application_amendment_party_check
    CHECK (purpose <> 'profile_amendment' OR length(party_ref) > 0);

-- +goose Down
ALTER TABLE party_application DROP CONSTRAINT party_application_amendment_party_check;
ALTER TABLE party_application DROP CONSTRAINT party_application_prior_party_revision_check;
ALTER TABLE party_application DROP COLUMN prior_party_revision;
ALTER TABLE party_application DROP CONSTRAINT party_application_purpose_check;
ALTER TABLE party_application
    ADD CONSTRAINT party_application_purpose_check
    CHECK (purpose IN ('full', 'light'));
