-- +goose Up
-- The simulated Enforcement receiver holds one non-filer case request per
-- request reference. A redelivery with the same reference leaves the first
-- row unchanged.
CREATE TABLE enforcement.case_request (
    request_reference        text        PRIMARY KEY CHECK (length(request_reference) > 0),
    taxpayer_reference       text        NOT NULL CHECK (length(taxpayer_reference) > 0),
    registration_reference   text        NOT NULL CHECK (length(registration_reference) > 0),
    tax_type                 text        NOT NULL CHECK (length(tax_type) > 0),
    obligations              jsonb       NOT NULL CHECK (jsonb_typeof(obligations) = 'array'),
    collection_actions_blocked boolean   NOT NULL,
    requested_on             text        NOT NULL CHECK (requested_on ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'),
    received_at              timestamptz NOT NULL
);

ALTER TABLE enforcement.case_request OWNER TO civiclevy_owner;

REVOKE ALL ON enforcement.case_request FROM PUBLIC, civiclevy_runtime, civiclevy_enforcement_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON enforcement.case_request TO civiclevy_enforcement_runtime;

-- +goose Down
DROP TABLE enforcement.case_request;
