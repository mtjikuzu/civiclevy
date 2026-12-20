-- +goose Up
-- Quarantined migrated records stay dormant and unverified outside the active
-- register. Their partial correction lives in the existing party draft store
-- and is referenced here by the draft reference.
CREATE TABLE quarantine_record (
    reference          text        PRIMARY KEY CHECK (length(reference) > 0),
    source             text        NOT NULL DEFAULT '',
    source_row         integer     NOT NULL DEFAULT 0 CHECK (source_row >= 0),
    tin                text        NOT NULL DEFAULT '',
    kind               text        NOT NULL DEFAULT '',
    reason             text        NOT NULL DEFAULT '',
    draft_reference    text        NOT NULL REFERENCES party_application(reference),
    taxpayer_reference text        NOT NULL DEFAULT '',
    office             text        NOT NULL DEFAULT '',
    state              text        NOT NULL CHECK (state IN ('quarantined', 'released')),
    verified           boolean     NOT NULL DEFAULT false,
    dormant            boolean     NOT NULL DEFAULT true,
    created_at         timestamptz NOT NULL,
    updated_at         timestamptz NOT NULL,
    released_at        timestamptz,
    CONSTRAINT quarantine_record_unverified_check CHECK (
        state = 'released'
        OR (verified = false AND dormant = true AND released_at IS NULL AND taxpayer_reference = '')
    )
);

CREATE INDEX quarantine_record_tin_idx ON quarantine_record (tin) WHERE tin <> '';
CREATE INDEX quarantine_record_draft_idx ON quarantine_record (draft_reference);

-- +goose Down
DROP INDEX IF EXISTS quarantine_record_draft_idx;
DROP INDEX IF EXISTS quarantine_record_tin_idx;
DROP TABLE IF EXISTS quarantine_record;
