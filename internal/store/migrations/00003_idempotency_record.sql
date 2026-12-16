-- +goose Up
CREATE TABLE idempotency_record (
    principal    text        NOT NULL,
    key          text        NOT NULL,
    request_hash text        NOT NULL,
    state        text        NOT NULL DEFAULT 'in_progress',
    status       integer     NOT NULL DEFAULT 0,
    headers      jsonb       NOT NULL DEFAULT '{}',
    body         bytea       NOT NULL DEFAULT '',
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (principal, key),
    CHECK (state IN ('in_progress', 'completed'))
);

-- +goose Down
DROP TABLE idempotency_record;
