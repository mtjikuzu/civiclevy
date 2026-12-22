-- +goose Up
CREATE TABLE job_item_failure (
    job text NOT NULL,
    scope text NOT NULL,
    due_window timestamptz NOT NULL,
    item_id bigint NOT NULL,
    attempts integer NOT NULL CHECK (attempts > 0),
    PRIMARY KEY (job, scope, due_window, item_id),
    FOREIGN KEY (job, scope, due_window) REFERENCES job_run (job, scope, due_window)
);

-- +goose Down
DROP TABLE job_item_failure;
