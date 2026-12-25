-- +goose Up
-- Filing's own copy of registry mandate facts. One row per mandate, with the
-- scope (action and tax type) in child rows. Filing never reads the registry's
-- mandate table; events and the registry snapshot feed this view.
CREATE TABLE filing.mandate_view (
    mandate_reference        text PRIMARY KEY CHECK (length(mandate_reference) > 0),
    client_reference         text NOT NULL DEFAULT '',
    representative_reference text NOT NULL DEFAULT '',
    representative_principal text NOT NULL DEFAULT '',
    valid_from               text NOT NULL DEFAULT '',
    valid_until              text NOT NULL DEFAULT '',
    state                    text NOT NULL CHECK (length(state) > 0),
    ended_at                 timestamptz,
    revision                 integer NOT NULL DEFAULT 0 CHECK (revision >= 0),
    updated_at               timestamptz NOT NULL,
    CONSTRAINT mandate_view_dates_check
        CHECK (length(valid_from) = 0 OR length(valid_until) = 0 OR valid_until > valid_from)
);
ALTER TABLE filing.mandate_view OWNER TO civiclevy_owner;

REVOKE ALL ON filing.mandate_view FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.mandate_view TO civiclevy_filing_runtime;

CREATE INDEX mandate_view_client_idx
    ON filing.mandate_view (client_reference);
CREATE INDEX mandate_view_representative_idx
    ON filing.mandate_view (representative_reference);

CREATE TABLE filing.mandate_view_scope (
    mandate_reference text NOT NULL REFERENCES filing.mandate_view (mandate_reference) ON DELETE CASCADE,
    action            text NOT NULL CHECK (length(action) > 0),
    tax_type          text NOT NULL CHECK (length(tax_type) > 0),
    PRIMARY KEY (mandate_reference, action, tax_type)
);
ALTER TABLE filing.mandate_view_scope OWNER TO civiclevy_owner;

REVOKE ALL ON filing.mandate_view_scope FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.mandate_view_scope TO civiclevy_filing_runtime;

CREATE INDEX mandate_view_scope_action_idx
    ON filing.mandate_view_scope (action, tax_type, mandate_reference);

-- +goose Down
DROP INDEX mandate_view_scope_action_idx;
DROP TABLE filing.mandate_view_scope;
DROP INDEX mandate_view_representative_idx;
DROP INDEX mandate_view_client_idx;
DROP TABLE filing.mandate_view;
