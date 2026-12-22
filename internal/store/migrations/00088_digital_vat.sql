-- +goose Up
ALTER TABLE party_application
    DROP CONSTRAINT party_application_purpose_check,
    ADD CONSTRAINT party_application_purpose_check
        CHECK (purpose IN ('full', 'light', 'profile_amendment', 'conversion', 'digital_vat')),
    ADD CONSTRAINT digital_vat_online_check CHECK (purpose <> 'digital_vat' OR
        (kind = 'organisation' AND source = 'self_service' AND owner <> '' AND owner = maker));

-- +goose Down
ALTER TABLE party_application
    DROP CONSTRAINT digital_vat_online_check,
    DROP CONSTRAINT party_application_purpose_check,
    ADD CONSTRAINT party_application_purpose_check
        CHECK (purpose IN ('full', 'light', 'profile_amendment', 'conversion'));
