-- +goose Up
CREATE TABLE job_run (
    job text NOT NULL CHECK (char_length(job) > 0),
    scope text NOT NULL CHECK (char_length(scope) > 0),
    due_window timestamptz NOT NULL,
    cutoff timestamptz NOT NULL,
    token bigint NOT NULL DEFAULT 1 CHECK (token > 0),
    expires_at timestamptz NOT NULL,
    progress bigint NOT NULL DEFAULT 0 CHECK (progress >= 0),
    completed_at timestamptz,
    PRIMARY KEY (job, scope, due_window)
);

-- +goose Down
DROP TABLE job_run;
