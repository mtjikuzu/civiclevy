-- +goose Up
-- Filing's local view of relief holds consumed from Enforcement and one
-- checkpoint per consumed source so freshness is judged without calling the
-- relief owner.
CREATE TABLE filing.relief_hold_view (
    hold_reference           text        PRIMARY KEY CHECK (length(hold_reference) > 0),
    registration_reference   text        NOT NULL DEFAULT '',
    taxpayer_reference       text        NOT NULL DEFAULT '',
    tax_type                 text        NOT NULL DEFAULT '',
    placed_at                timestamptz,
    lifted_at                timestamptz,
    CONSTRAINT relief_hold_view_scope_check CHECK (
        length(registration_reference) > 0
        OR (length(taxpayer_reference) > 0 AND length(tax_type) > 0)
    )
);
ALTER TABLE filing.relief_hold_view OWNER TO civiclevy_owner;

REVOKE ALL ON filing.relief_hold_view FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.relief_hold_view TO civiclevy_filing_runtime;

CREATE TABLE filing.source_checkpoint (
    source          text        PRIMARY KEY CHECK (length(source) > 0),
    last_event_time timestamptz NOT NULL
);
ALTER TABLE filing.source_checkpoint OWNER TO civiclevy_owner;

REVOKE ALL ON filing.source_checkpoint FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.source_checkpoint TO civiclevy_filing_runtime;

CREATE INDEX relief_hold_view_registration_idx
    ON filing.relief_hold_view (registration_reference)
    WHERE length(registration_reference) > 0;

CREATE INDEX relief_hold_view_taxpayer_idx
    ON filing.relief_hold_view (taxpayer_reference, tax_type)
    WHERE length(taxpayer_reference) > 0;

-- +goose Down
DROP INDEX filing.relief_hold_view_taxpayer_idx;
DROP INDEX filing.relief_hold_view_registration_idx;
DROP TABLE filing.source_checkpoint;
DROP TABLE filing.relief_hold_view;
