-- +goose Up
-- One uploaded operator claim file with its parsed rows. The digest is unique
-- so uploading the same file again creates nothing new. Rows are validated and
-- answered one by one, and accepted rows become tourist claims.
CREATE TABLE payments.tourist_claim_batch (
    reference      text        PRIMARY KEY CHECK (length(btrim(reference)) > 0),
    uploader       text        NOT NULL CHECK (length(btrim(uploader)) > 0),
    file_format    text        NOT NULL CHECK (file_format IN ('json', 'csv')),
    file_digest    text        NOT NULL CHECK (length(btrim(file_digest)) > 0),
    total_rows     integer     NOT NULL CHECK (total_rows > 0),
    processed_rows integer     NOT NULL DEFAULT 0 CHECK (processed_rows >= 0 AND processed_rows <= total_rows),
    accepted_rows  integer     NOT NULL DEFAULT 0 CHECK (accepted_rows >= 0),
    refused_rows   integer     NOT NULL DEFAULT 0 CHECK (refused_rows >= 0),
    state          text        NOT NULL CHECK (state IN ('queued', 'running', 'complete')),
    pack_version   text        NOT NULL CHECK (length(btrim(pack_version)) > 0),
    created_at     timestamptz NOT NULL,
    completed_at   timestamptz,
    revision       integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    CONSTRAINT tourist_claim_batch_file_loaded_once UNIQUE (file_digest),
    CHECK (accepted_rows + refused_rows = processed_rows),
    CHECK ((state = 'complete') = (completed_at IS NOT NULL))
);

CREATE TABLE payments.tourist_claim_batch_row (
    id         bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    batch      text        NOT NULL REFERENCES payments.tourist_claim_batch(reference),
    row_number integer     NOT NULL CHECK (row_number >= 1),
    input      jsonb       NOT NULL CHECK (jsonb_typeof(input) = 'object'),
    outcome    text        NOT NULL DEFAULT 'pending' CHECK (outcome IN ('pending', 'accepted', 'refused')),
    claim      text        NOT NULL DEFAULT '',
    issues     jsonb       NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(issues) = 'array'),
    CONSTRAINT tourist_claim_batch_row_once UNIQUE (batch, row_number),
    CHECK ((outcome = 'accepted') = (length(btrim(claim)) > 0))
);

CREATE INDEX tourist_claim_batch_row_pending
    ON payments.tourist_claim_batch_row (id)
    WHERE outcome = 'pending';

ALTER TABLE payments.tourist_claim_batch OWNER TO civiclevy_owner;
ALTER TABLE payments.tourist_claim_batch_row OWNER TO civiclevy_owner;
REVOKE ALL ON payments.tourist_claim_batch, payments.tourist_claim_batch_row FROM PUBLIC, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.tourist_claim_batch, payments.tourist_claim_batch_row TO civiclevy_payments_runtime;
GRANT UPDATE (state, processed_rows, accepted_rows, refused_rows, completed_at, revision)
    ON payments.tourist_claim_batch TO civiclevy_payments_runtime;
GRANT UPDATE (outcome, claim, issues) ON payments.tourist_claim_batch_row TO civiclevy_payments_runtime;
GRANT USAGE ON SEQUENCE payments.tourist_claim_batch_row_id_seq TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.tourist_claim_batch_row;
DROP TABLE payments.tourist_claim_batch;
