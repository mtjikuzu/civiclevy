-- +goose Up
-- A background schedule upload stores the accepted file and its progress.
-- Staged rows and their issues accumulate page by page; the draft changes
-- only when the whole file is clean. One file per return, schedule and digest
-- is stored once, and one upload may be active per return.
CREATE TABLE filing.schedule_upload (
    reference          text        PRIMARY KEY CHECK (length(reference) > 0),
    "return"           text        NOT NULL REFERENCES filing.tax_return(reference) ON DELETE CASCADE,
    schedule_code      text        NOT NULL CHECK (length(schedule_code) > 0),
    definition_version integer     NOT NULL CHECK (definition_version >= 1),
    state              text        NOT NULL DEFAULT 'queued' CHECK (state IN
                           ('queued', 'running', 'complete', 'failed')),
    file_name          text        NOT NULL DEFAULT '',
    content_type       text        NOT NULL DEFAULT '',
    file_format        text        NOT NULL CHECK (file_format IN ('csv', 'json')),
    file_digest        text        NOT NULL CHECK (file_digest ~ '^[0-9a-f]{64}$'),
    file_bytes         bytea       NOT NULL,
    total_rows         integer     NOT NULL DEFAULT 0 CHECK (total_rows >= 0),
    processed_rows     integer     NOT NULL DEFAULT 0 CHECK (processed_rows >= 0),
    issue_count        integer     NOT NULL DEFAULT 0 CHECK (issue_count >= 0),
    created_by         text        NOT NULL CHECK (length(created_by) > 0),
    created_at         timestamptz NOT NULL,
    completed_at       timestamptz,
    CONSTRAINT schedule_upload_progress_check CHECK (processed_rows <= total_rows),
    CONSTRAINT schedule_upload_file_key UNIQUE ("return", schedule_code, file_digest)
);
ALTER TABLE filing.schedule_upload OWNER TO civiclevy_owner;

CREATE UNIQUE INDEX schedule_upload_active_idx
    ON filing.schedule_upload ("return")
    WHERE state IN ('queued', 'running');

REVOKE ALL ON filing.schedule_upload FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.schedule_upload TO civiclevy_filing_runtime;

-- One staged row per upload and row number. Issues are the row's shape and
-- row-rule failures in declaration order; a clean row holds an empty array.
CREATE TABLE filing.schedule_upload_row (
    upload    text    NOT NULL REFERENCES filing.schedule_upload(reference) ON DELETE CASCADE,
    row_no    integer NOT NULL CHECK (row_no >= 1),
    row_key   text    NOT NULL DEFAULT '',
    content   jsonb   NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(content) = 'object'),
    issues    jsonb   NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(issues) = 'array'),
    PRIMARY KEY (upload, row_no)
);
ALTER TABLE filing.schedule_upload_row OWNER TO civiclevy_owner;

REVOKE ALL ON filing.schedule_upload_row FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.schedule_upload_row TO civiclevy_filing_runtime;

-- +goose Down
DROP TABLE filing.schedule_upload_row;
DROP INDEX filing.schedule_upload_active_idx;
DROP TABLE filing.schedule_upload;
