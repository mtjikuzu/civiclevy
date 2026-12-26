-- +goose Up
-- One record per decoded paper barcode payload. The payload digest is unique
-- so scanning the same barcode twice is refused. A full payload stores the
-- import-checked content that becomes the document's single capture pass.
CREATE TABLE filing.paper_barcode_decoding (
    reference              text        PRIMARY KEY CHECK (length(reference) > 0),
    payload_digest         text        NOT NULL UNIQUE CHECK (payload_digest ~ '^[0-9a-f]{64}$'),
    kind                   text        NOT NULL CHECK (kind IN ('token', 'payload')),
    token                  text        NOT NULL CHECK (length(token) > 0),
    prepopulated_return    text        REFERENCES filing.prepopulated_return(reference),
    document               text        REFERENCES filing.paper_document(reference),
    registration_reference text        NOT NULL CHECK (length(registration_reference) > 0),
    obligation             text        NOT NULL REFERENCES filing.obligation(reference),
    taxpayer_reference     text        NOT NULL CHECK (length(taxpayer_reference) > 0),
    tin                    text        NOT NULL CHECK (length(tin) > 0),
    return_type            text        NOT NULL CHECK (length(return_type) > 0),
    period_start           text        NOT NULL CHECK (period_start ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'),
    period_end             text        NOT NULL CHECK (period_end ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'),
    office                 text        NOT NULL CHECK (length(office) > 0),
    capture_mode           text        NOT NULL CHECK (capture_mode IN
                               ('front', 'single', 'double', 'barcode')),
    content                jsonb       NOT NULL DEFAULT '{}'::jsonb
                               CHECK (jsonb_typeof(content) = 'object'),
    decoded_by             text        NOT NULL CHECK (length(decoded_by) > 0),
    decoded_at             timestamptz NOT NULL
);
ALTER TABLE filing.paper_barcode_decoding OWNER TO civiclevy_owner;

CREATE INDEX paper_barcode_decoding_obligation_idx
    ON filing.paper_barcode_decoding (obligation);
CREATE INDEX paper_barcode_decoding_document_idx
    ON filing.paper_barcode_decoding (document)
    WHERE document IS NOT NULL;

REVOKE ALL ON filing.paper_barcode_decoding FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.paper_barcode_decoding TO civiclevy_filing_runtime;

-- +goose Down
DROP INDEX paper_barcode_decoding_document_idx;
DROP INDEX paper_barcode_decoding_obligation_idx;
DROP TABLE filing.paper_barcode_decoding;
