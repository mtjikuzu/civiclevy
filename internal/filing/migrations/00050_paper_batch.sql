-- +goose Up
-- A paper batch groups received counter documents of one office and one return
-- type into a dispatch lot of at most the pack batch size. Its documents join
-- the batch and move from received to batched in the same transaction. Counts,
-- sent and received officers and allocation arrive with later items.
CREATE TABLE filing.paper_batch (
    reference      text        PRIMARY KEY CHECK (length(reference) > 0),
    office         text        NOT NULL CHECK (length(office) > 0),
    return_type    text        NOT NULL CHECK (length(return_type) > 0),
    state          text        NOT NULL DEFAULT 'created' CHECK (state IN
                       ('created', 'prepared', 'sent', 'received',
                        'allocated', 'pending_reallocation', 'completed')),
    system_count   integer     NOT NULL DEFAULT 0 CHECK (system_count >= 0),
    sent_count     integer     NOT NULL DEFAULT 0 CHECK (sent_count >= 0),
    received_count integer     NOT NULL DEFAULT 0 CHECK (received_count >= 0),
    allocated_to   text        NOT NULL DEFAULT '',
    revision       integer     NOT NULL DEFAULT 1 CHECK (revision >= 1)
);
ALTER TABLE filing.paper_batch OWNER TO civiclevy_owner;

CREATE INDEX paper_batch_office_idx
    ON filing.paper_batch (office, return_type, state);
CREATE INDEX paper_document_batch_idx
    ON filing.paper_document (batch);

REVOKE ALL ON filing.paper_batch FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE ON filing.paper_batch TO civiclevy_filing_runtime;

-- +goose Down
DROP INDEX filing.paper_document_batch_idx;
DROP INDEX filing.paper_batch_office_idx;
DROP TABLE filing.paper_batch;
