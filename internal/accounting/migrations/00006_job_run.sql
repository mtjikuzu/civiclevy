-- +goose Up
-- Accounting owns the business run. The token, heartbeat and fencing
-- progress belong to the shared runner in core.job_run.
CREATE TABLE accounting.job_run (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind text NOT NULL CHECK (btrim(kind) <> ''),
    as_of date NOT NULL,
    cutoff timestamptz NOT NULL,
    pack_version text NOT NULL CHECK (btrim(pack_version) <> ''),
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

CREATE UNIQUE INDEX job_run_active_kind ON accounting.job_run (kind)
    WHERE state IN ('claimed', 'running');
CREATE INDEX job_run_by_kind ON accounting.job_run (kind, id DESC);

ALTER TABLE accounting.job_run OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.job_run FROM PUBLIC, civiclevy_accounting_runtime;
GRANT SELECT, INSERT, UPDATE (state, processed, failed, checkpoint, finished_at, revision)
    ON accounting.job_run TO civiclevy_accounting_runtime;
GRANT USAGE ON SEQUENCE accounting.job_run_id_seq TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.job_run;
