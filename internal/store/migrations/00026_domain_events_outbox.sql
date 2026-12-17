-- +goose Up
CREATE TABLE domain_events_outbox (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id     text        NOT NULL UNIQUE,
    specversion  text        NOT NULL CHECK (specversion = '1.0'),
    event_type   text        NOT NULL,
    source       text        NOT NULL,
    subject      text        NOT NULL,
    revision     integer     NOT NULL,
    sequence     integer     NOT NULL CHECK (sequence > 0),
    event_time   timestamptz NOT NULL,
    data         jsonb       NOT NULL,
    envelope     jsonb       NOT NULL,
    published_at timestamptz,
    CONSTRAINT domain_events_outbox_subject_sequence_key UNIQUE (subject, revision, sequence)
);

CREATE INDEX domain_events_outbox_subject_order_idx
    ON domain_events_outbox (subject, revision, sequence);

-- +goose Down
DROP INDEX domain_events_outbox_subject_order_idx;
DROP TABLE domain_events_outbox;
