-- +goose Up
CREATE TABLE register_statistics (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    cutoff timestamptz NOT NULL,
    totals jsonb NOT NULL CHECK (jsonb_typeof(totals) = 'object')
);

-- +goose Down
DROP TABLE register_statistics;
