-- +goose Up
-- Version one inherits the registration's eventual effective start and flags.
-- This also preserves registrations created before declarations were collected.
ALTER TABLE type_registration_details
    DROP CONSTRAINT type_registration_details_pkey,
    ADD COLUMN version integer NOT NULL DEFAULT 1 CHECK (version > 0),
    ADD COLUMN revision integer NOT NULL DEFAULT 1,
    ADD COLUMN effective_start date,
    ADD COLUMN effective_end date,
    ADD COLUMN maker text,
    ADD COLUMN approved_by text,
    ADD COLUMN provisional boolean,
    ADD COLUMN dormant boolean,
    ADD COLUMN exempt boolean,
    ADD PRIMARY KEY (registration, version),
    ADD CHECK (approved_by IS NULL OR approved_by IS DISTINCT FROM maker),
    ADD CHECK (effective_end >= effective_start),
    ADD CHECK (
        (version = 1 AND effective_start IS NULL AND maker IS NULL AND approved_by IS NULL)
        OR (version > 1 AND effective_start IS NOT NULL AND details IS NOT NULL AND maker IS NOT NULL
            AND ((approved_by IS NULL AND effective_end IS NULL)
                OR (approved_by IS NOT NULL AND provisional IS NOT NULL AND dormant IS NOT NULL AND exempt IS NOT NULL)))
    );

CREATE UNIQUE INDEX type_details_open ON type_registration_details (registration)
    WHERE effective_end IS NULL AND (version = 1 OR approved_by IS NOT NULL);
CREATE UNIQUE INDEX type_details_pending ON type_registration_details (registration)
    WHERE version > 1 AND approved_by IS NULL;

-- +goose Down
DELETE FROM type_registration_details WHERE version > 1;
ALTER TABLE type_registration_details
    DROP CONSTRAINT type_registration_details_pkey,
    DROP COLUMN version, DROP COLUMN revision, DROP COLUMN effective_start, DROP COLUMN effective_end,
    DROP COLUMN maker, DROP COLUMN approved_by, DROP COLUMN provisional, DROP COLUMN dormant, DROP COLUMN exempt,
    ADD PRIMARY KEY (registration);
