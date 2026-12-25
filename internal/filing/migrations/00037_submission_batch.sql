-- +goose Up
-- Bulk return submission batches accepted from a mandated agent. The header
-- row holds the submitter, state and counts; each item holds its client,
-- period, payload, derived idempotency key and independent outcome.
CREATE TABLE filing.submission_batch (
    reference      text        PRIMARY KEY CHECK (length(reference) > 0),
    submitter      text        NOT NULL CHECK (length(submitter) > 0),
    state          text        NOT NULL DEFAULT 'pending' CHECK (state IN
                       ('pending', 'processing', 'completed')),
    total_count    integer     NOT NULL CHECK (total_count >= 1),
    accepted_count integer     NOT NULL DEFAULT 0 CHECK (accepted_count >= 0),
    refused_count  integer     NOT NULL DEFAULT 0 CHECK (refused_count >= 0),
    revision       integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at     timestamptz NOT NULL,
    completed_at   timestamptz,
    CONSTRAINT submission_batch_counts_check
        CHECK (accepted_count + refused_count <= total_count),
    CONSTRAINT submission_batch_completed_at_check
        CHECK ((state = 'completed') = (completed_at IS NOT NULL))
);
ALTER TABLE filing.submission_batch OWNER TO civiclevy_owner;
REVOKE ALL ON filing.submission_batch FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.submission_batch TO civiclevy_filing_runtime;

CREATE TABLE filing.submission_batch_item (
    batch                 text        NOT NULL REFERENCES filing.submission_batch(reference),
    position              integer     NOT NULL CHECK (position >= 0),
    client_tin            text        NOT NULL DEFAULT '',
    return_type           text        NOT NULL DEFAULT '',
    period_start          text        NOT NULL DEFAULT '',
    content               jsonb       NOT NULL DEFAULT '{"fields":{}}'::jsonb
                                      CHECK (jsonb_typeof(content) = 'object'),
    acknowledged_warnings jsonb       NOT NULL DEFAULT '[]'::jsonb
                                      CHECK (jsonb_typeof(acknowledged_warnings) = 'array'),
    idempotency_key       text        NOT NULL UNIQUE CHECK (length(idempotency_key) > 0),
    outcome               text        NOT NULL DEFAULT 'pending' CHECK (outcome IN
                              ('pending', 'accepted', 'refused')),
    reason                text        NOT NULL DEFAULT '',
    issues                jsonb       NOT NULL DEFAULT '[]'::jsonb
                                      CHECK (jsonb_typeof(issues) = 'array'),
    resulting_return      text        NOT NULL DEFAULT '',
    resulting_version     integer     NOT NULL DEFAULT 0 CHECK (resulting_version >= 0),
    resulting_receipt     text        NOT NULL DEFAULT '',
    PRIMARY KEY (batch, position),
    CONSTRAINT submission_batch_item_result_check CHECK (
        (outcome = 'accepted' AND reason = '' AND resulting_return <> '' AND resulting_version >= 1)
        OR (outcome = 'refused' AND reason <> '' AND resulting_return = '' AND resulting_version = 0)
        OR (outcome = 'pending' AND reason = '' AND resulting_return = '' AND resulting_version = 0)
    )
);
ALTER TABLE filing.submission_batch_item OWNER TO civiclevy_owner;
CREATE INDEX submission_batch_item_pending_idx
    ON filing.submission_batch_item (batch, position) WHERE outcome = 'pending';
REVOKE ALL ON filing.submission_batch_item FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.submission_batch_item TO civiclevy_filing_runtime;

-- +goose Down
DROP INDEX filing.submission_batch_item_pending_idx;
DROP TABLE filing.submission_batch_item;
DROP TABLE filing.submission_batch;
