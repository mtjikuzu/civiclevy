-- +goose Up
CREATE TABLE accounting.inbox_event (
    event_id text PRIMARY KEY CHECK (length(event_id) > 0)
);

-- A local copy of registry facts for account identity and officer scope.
CREATE TABLE accounting.registration_view (
    registration_reference text NOT NULL CHECK (length(registration_reference) > 0),
    tax_type                text NOT NULL CHECK (length(tax_type) > 0),
    taxpayer_reference      text NOT NULL CHECK (length(taxpayer_reference) > 0),
    office                  text NOT NULL CHECK (length(office) > 0),
    registration_status     text NOT NULL CHECK (length(registration_status) > 0),
    tax_type_status         text NOT NULL CHECK (length(tax_type_status) > 0),
    registry_revision       integer NOT NULL CHECK (registry_revision > 0),
    PRIMARY KEY (registration_reference, tax_type)
);

CREATE INDEX registration_view_taxpayer_idx ON accounting.registration_view (taxpayer_reference);

ALTER TABLE accounting.inbox_event OWNER TO civiclevy_owner;
ALTER TABLE accounting.registration_view OWNER TO civiclevy_owner;

REVOKE ALL ON accounting.inbox_event, accounting.registration_view
    FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.inbox_event TO civiclevy_accounting_runtime;
GRANT SELECT, INSERT, UPDATE ON accounting.registration_view TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.registration_view;
DROP TABLE accounting.inbox_event;
