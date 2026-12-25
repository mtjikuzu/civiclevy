-- +goose Up
-- Registry's small projection of accepted Filing return versions. The registry
-- consumes return_submitted into this table so the dormancy rule never reads
-- Filing tables. Each event id is applied once in the transaction that also
-- appends the qualifying taxpayer activity.
CREATE TABLE registry.filing_return_activity (
    event_id               text        PRIMARY KEY CHECK (length(event_id) > 0),
    taxpayer_reference     text        NOT NULL CHECK (length(taxpayer_reference) > 0),
    registration_reference text        NOT NULL CHECK (length(registration_reference) > 0),
    return_reference       text        NOT NULL CHECK (length(return_reference) > 0),
    return_version         integer     NOT NULL CHECK (return_version > 0),
    nil_return             boolean     NOT NULL,
    filed_on               date        NOT NULL,
    filed_at               timestamptz NOT NULL,
    counts_as_activity     boolean     NOT NULL,
    recorded_at            timestamptz NOT NULL
);

CREATE INDEX filing_return_activity_taxpayer_idx
    ON registry.filing_return_activity (taxpayer_reference, filed_on DESC);

ALTER TABLE registry.filing_return_activity OWNER TO civiclevy_owner;

REVOKE ALL ON registry.filing_return_activity FROM PUBLIC, civiclevy_runtime;
GRANT SELECT, INSERT ON registry.filing_return_activity TO civiclevy_runtime;

-- +goose Down
DROP INDEX IF EXISTS registry.filing_return_activity_taxpayer_idx;
DROP TABLE IF EXISTS registry.filing_return_activity;
