-- +goose Up
CREATE TABLE taxpayer (
    reference     text        PRIMARY KEY,
    party         text        NOT NULL UNIQUE,
    tin           text        NOT NULL UNIQUE CHECK (length(tin) > 0),
    registered_on date        NOT NULL,
    status        text        NOT NULL CHECK (status IN ('active')),
    created_at    timestamptz NOT NULL
);

CREATE TABLE tin_sequence (
    id          integer PRIMARY KEY CHECK (id = 1),
    next_serial bigint  NOT NULL CHECK (next_serial >= 1)
);

INSERT INTO tin_sequence (id, next_serial) VALUES (1, 1);

-- +goose Down
DROP TABLE tin_sequence;
DROP TABLE taxpayer;
