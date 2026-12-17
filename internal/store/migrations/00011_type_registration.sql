-- +goose Up
CREATE TABLE type_registration (
    reference          text        PRIMARY KEY,
    taxpayer           text        NOT NULL REFERENCES taxpayer(reference),
    type               text        NOT NULL CHECK (length(type) > 0 AND length(type) <= 40),
    state              text        NOT NULL CHECK (state IN ('pending', 'approved', 'rejected', 'active', 'suspended', 'closed', 'cancelled')),
    requested_start    date        NOT NULL,
    requester          text        NOT NULL CHECK (length(requester) > 0),
    requested_at       timestamptz NOT NULL,
    voluntary          boolean     NOT NULL DEFAULT false,
    pack_version       text        NOT NULL CHECK (length(pack_version) > 0),
    source_application text        NOT NULL DEFAULT '',
    revision           integer     NOT NULL CHECK (revision >= 1),
    effective_start    date,
    effective_end      date,
    frequency          text,
    first_period_start date,
    created_at         timestamptz NOT NULL,
    updated_at         timestamptz NOT NULL,
    CONSTRAINT type_registration_effective_dates_check
        CHECK (effective_start IS NULL OR effective_end IS NULL OR effective_end >= effective_start)
);

CREATE UNIQUE INDEX type_registration_one_reserved_per_taxpayer_type
    ON type_registration (taxpayer, type)
    WHERE state IN ('pending', 'approved', 'active', 'suspended');

CREATE INDEX type_registration_taxpayer_idx ON type_registration (taxpayer, requested_at, reference);

CREATE TABLE type_registration_contributor (
    registration text NOT NULL REFERENCES type_registration(reference),
    principal    text NOT NULL,
    PRIMARY KEY (registration, principal)
);

-- +goose Down
DROP TABLE type_registration_contributor;
DROP INDEX type_registration_one_reserved_per_taxpayer_type;
DROP INDEX type_registration_taxpayer_idx;
DROP TABLE type_registration;
