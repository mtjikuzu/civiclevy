-- +goose Up
ALTER TABLE type_registration
    ADD COLUMN dormant boolean NOT NULL DEFAULT false,
    ADD COLUMN exempt boolean NOT NULL DEFAULT false;

CREATE TABLE type_registration_details (
    registration text PRIMARY KEY REFERENCES type_registration(reference) ON DELETE CASCADE,
    details jsonb CHECK (jsonb_typeof(details) = 'object')
);

-- Preserve the distinction between a legacy selection and a declaration.
INSERT INTO type_registration_details (registration) SELECT reference FROM type_registration;

-- +goose Down
DROP TABLE type_registration_details;
ALTER TABLE type_registration DROP COLUMN dormant, DROP COLUMN exempt;
