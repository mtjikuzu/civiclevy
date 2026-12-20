-- +goose Up
-- Optional, non-blocking paper archive receipt tracking on accepted transfers.
-- The digital dossier handover and acceptance never depend on a paper barcode.
CREATE TABLE physical_archive_receipt (
    reference   text        PRIMARY KEY CHECK (length(reference) > 0),
    transfer    text        NOT NULL REFERENCES transfer_case(reference),
    taxpayer    text        NOT NULL REFERENCES taxpayer(reference),
    barcode     text        NOT NULL CHECK (length(barcode) > 0),
    office      text        NOT NULL CHECK (length(office) > 0),
    received_by text        NOT NULL CHECK (length(received_by) > 0),
    pack_version text       NOT NULL DEFAULT '',
    received_at timestamptz NOT NULL,
    UNIQUE (transfer, barcode)
);
CREATE INDEX physical_archive_receipt_transfer_idx
    ON physical_archive_receipt (transfer, received_at, reference);

-- +goose Down
DROP INDEX IF EXISTS physical_archive_receipt_transfer_idx;
DROP TABLE physical_archive_receipt;
