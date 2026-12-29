-- +goose Up
-- Payments owns the durable run. Leases, fencing tokens and progress live in
-- core.job_run through the shared job runner.
CREATE TABLE payments.job_run (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind text NOT NULL CHECK (btrim(kind) <> ''),
    cutoff timestamptz NOT NULL,
    state text NOT NULL CHECK (state IN ('claimed', 'running', 'stopped', 'finished')),
    processed bigint NOT NULL DEFAULT 0 CHECK (processed >= 0),
    failed bigint NOT NULL DEFAULT 0 CHECK (failed >= 0),
    checkpoint text NOT NULL DEFAULT '',
    started_at timestamptz NOT NULL,
    finished_at timestamptz,
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    CHECK ((state = 'finished') = (finished_at IS NOT NULL)),
    CHECK ((processed = 0) = (checkpoint = ''))
);

CREATE UNIQUE INDEX job_run_active_kind ON payments.job_run (kind)
    WHERE state IN ('claimed', 'running');
CREATE INDEX job_run_by_kind ON payments.job_run (kind, id DESC);

ALTER TABLE payments.job_run OWNER TO civiclevy_owner;
REVOKE ALL ON payments.job_run FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON payments.job_run TO civiclevy_payments_runtime;
GRANT USAGE ON SEQUENCE payments.job_run_id_seq TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.job_run;
