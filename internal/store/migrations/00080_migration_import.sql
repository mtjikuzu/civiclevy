-- +goose Up
CREATE TABLE migration_batch (
    source text PRIMARY KEY CHECK (length(btrim(source)) > 0),
    fingerprint bytea NOT NULL,
    office text NOT NULL,
    uploader text NOT NULL,
    pack_version text NOT NULL,
    UNIQUE (source, uploader)
);

CREATE TABLE migration_cluster (
    source text NOT NULL,
    cluster integer NOT NULL,
    uploader text NOT NULL,
    members integer[] NOT NULL,
    score integer NOT NULL,
    decision text NOT NULL DEFAULT 'open' CHECK (decision IN ('open','distinct','exclude','keep_one')),
    reason text NOT NULL DEFAULT '',
    decided_by text,
    PRIMARY KEY (source, cluster),
    FOREIGN KEY (source, uploader) REFERENCES migration_batch(source, uploader),
    CHECK (decided_by IS DISTINCT FROM uploader),
    CHECK ((decision = 'open') = (decided_by IS NULL)),
    CHECK (decision <> 'distinct' OR length(btrim(reason)) > 0)
);

CREATE TABLE migration_row (
    source text NOT NULL REFERENCES migration_batch(source),
    row_key text NOT NULL CHECK (length(btrim(row_key)) > 0),
    row_no integer NOT NULL CHECK (row_no > 0),
    input jsonb NOT NULL,
    repeated jsonb NOT NULL,
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','failed','admitted','quarantined','skipped')),
    attempts integer NOT NULL DEFAULT 0,
    reference text NOT NULL DEFAULT '',
    issues jsonb NOT NULL DEFAULT '[]',
    PRIMARY KEY (source, row_key),
    UNIQUE (source, row_no)
);

-- +goose Down
DROP TABLE migration_row;
DROP TABLE migration_cluster;
DROP TABLE migration_batch;
