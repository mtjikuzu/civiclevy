-- +goose Up
-- A fact-of-filing receipt comes from a counter document, not from a return
-- version, so the version columns stay empty for that receipt kind. Electronic
-- receipts still name their accepted version.
ALTER TABLE filing.filing_receipt ALTER COLUMN "return" DROP NOT NULL;
ALTER TABLE filing.filing_receipt ALTER COLUMN version_no DROP NOT NULL;
ALTER TABLE filing.filing_receipt
    ADD CONSTRAINT filing_receipt_kind_target_check CHECK (
        (kind = 'electronic' AND "return" IS NOT NULL AND version_no IS NOT NULL)
        OR (kind = 'fact_of_filing' AND "return" IS NULL AND version_no IS NULL)
    );

-- One paper document received at the counter. The receipt is issued once in
-- the same transaction and the document keeps the stamp date as the legal
-- filing day. Batch, barcode and capture results arrive with later items.
CREATE TABLE filing.paper_document (
    reference              text        PRIMARY KEY CHECK (length(reference) > 0),
    receipt                text        NOT NULL UNIQUE REFERENCES filing.filing_receipt(reference),
    registration_reference text        NOT NULL CHECK (length(registration_reference) > 0),
    return_type            text        NOT NULL CHECK (length(return_type) > 0),
    obligation             text        NOT NULL REFERENCES filing.obligation(reference),
    stamp_date             text        NOT NULL CHECK (stamp_date ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'),
    office                 text        NOT NULL CHECK (length(office) > 0),
    capture_mode           text        NOT NULL CHECK (capture_mode IN
                              ('front', 'single', 'double', 'barcode')),
    state                  text        NOT NULL DEFAULT 'received' CHECK (state IN
                              ('received', 'in_capture', 'batched', 'missing',
                               'discarded', 'captured', 'corrected')),
    batch                  text        NOT NULL DEFAULT '',
    barcode_token          text        NOT NULL DEFAULT '',
    received_by            text        NOT NULL CHECK (length(received_by) > 0),
    resulting_return       text        NOT NULL DEFAULT '',
    resulting_version      integer     NOT NULL DEFAULT 0 CHECK (resulting_version >= 0),
    revision               integer     NOT NULL DEFAULT 1 CHECK (revision >= 1)
);
ALTER TABLE filing.paper_document OWNER TO civiclevy_owner;

CREATE INDEX paper_document_obligation_idx
    ON filing.paper_document (obligation);
CREATE INDEX paper_document_registration_idx
    ON filing.paper_document (registration_reference, return_type);

REVOKE ALL ON filing.paper_document FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.paper_document TO civiclevy_filing_runtime;

-- +goose Down
DROP INDEX filing.paper_document_registration_idx;
DROP INDEX filing.paper_document_obligation_idx;
DROP TABLE filing.paper_document;
ALTER TABLE filing.filing_receipt DROP CONSTRAINT filing_receipt_kind_target_check;
DELETE FROM filing.filing_receipt WHERE kind = 'fact_of_filing';
ALTER TABLE filing.filing_receipt ALTER COLUMN version_no SET NOT NULL;
ALTER TABLE filing.filing_receipt ALTER COLUMN "return" SET NOT NULL;
