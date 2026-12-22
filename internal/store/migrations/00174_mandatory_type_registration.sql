-- +goose Up
-- Keep the approval basis for scheduled activations across pack changes.
ALTER TABLE type_registration
    ADD COLUMN mandatory boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT mandatory_type_onboarding CHECK (
        NOT mandatory OR (source_application <> '' AND NOT voluntary AND NOT compulsory)
    );

-- +goose Down
ALTER TABLE type_registration DROP COLUMN mandatory;
