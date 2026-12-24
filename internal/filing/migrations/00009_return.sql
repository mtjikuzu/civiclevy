-- +goose Up
-- One return per obligation. A draft lives separately with its own revision;
-- submitted versions arrive with F1l. A position may only point at a version
-- that exists.
CREATE TABLE filing.tax_return (
    reference              text        PRIMARY KEY CHECK (length(reference) > 0),
    obligation             text        NOT NULL UNIQUE REFERENCES filing.obligation(reference),
    registration_reference text        NOT NULL CHECK (length(registration_reference) > 0),
    return_type            text        NOT NULL CHECK (length(return_type) > 0),
    standing_version       integer     NOT NULL DEFAULT 0 CHECK (standing_version >= 0),
    latest_version_no      integer     NOT NULL DEFAULT 0 CHECK (latest_version_no >= 0),
    review_flag            boolean     NOT NULL DEFAULT false,
    linked_return          text        NOT NULL DEFAULT '',
    revision               integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    CONSTRAINT tax_return_standing_exists CHECK (standing_version <= latest_version_no)
);
ALTER TABLE filing.tax_return OWNER TO civiclevy_owner;

CREATE INDEX tax_return_registration_idx
    ON filing.tax_return (registration_reference, return_type);

REVOKE ALL ON filing.tax_return FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.tax_return TO civiclevy_filing_runtime;

-- The editable draft pinned to the definition version chosen for the period.
-- Its content is a JSON object validated field by field before it is saved.
CREATE TABLE filing.return_draft (
    "return"           text        PRIMARY KEY REFERENCES filing.tax_return(reference) ON DELETE CASCADE,
    based_on_version   integer     NOT NULL DEFAULT 0 CHECK (based_on_version >= 0),
    definition_version integer     NOT NULL CHECK (definition_version >= 1),
    content            jsonb       NOT NULL DEFAULT '{"fields":{}}'::jsonb
                                   CHECK (jsonb_typeof(content) = 'object'),
    reason             text        NOT NULL DEFAULT '',
    revision           integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    updated_by         text        NOT NULL CHECK (length(updated_by) > 0)
);
ALTER TABLE filing.return_draft OWNER TO civiclevy_owner;

REVOKE ALL ON filing.return_draft FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.return_draft TO civiclevy_filing_runtime;

-- +goose Down
DROP TABLE filing.return_draft;
DROP INDEX filing.tax_return_registration_idx;
DROP TABLE filing.tax_return;
