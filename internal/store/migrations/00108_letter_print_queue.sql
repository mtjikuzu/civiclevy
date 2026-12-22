-- +goose Up
CREATE TABLE letter_print_queue (
    notice_id bigint PRIMARY KEY REFERENCES owner_notice(id),
    office text NOT NULL CHECK (length(btrim(office)) > 0),
    sealed_pdf bytea NOT NULL CHECK (octet_length(sealed_pdf) > 0),
    revision integer NOT NULL DEFAULT 1,
    batch_reference text,
    CHECK ((revision = 1 AND batch_reference IS NULL)
        OR (revision = 2 AND batch_reference IS NOT NULL AND length(btrim(batch_reference)) > 0))
);

CREATE INDEX letter_pending_by_office ON letter_print_queue (office, notice_id)
    WHERE batch_reference IS NULL;

-- +goose Down
DROP TABLE letter_print_queue;
