-- +goose Up
-- Payments report snapshots. The daily report_build job writes one complete
-- snapshot per report kind and day; readers only ever see a complete snapshot.
CREATE TABLE payments.report_snapshot (
    kind text NOT NULL CHECK (kind ~ '^[a-z][a-z0-9_]*$'),
    day date NOT NULL,
    state text NOT NULL CHECK (state IN ('building', 'complete')),
    pack_version text NOT NULL CHECK (length(btrim(pack_version)) > 0),
    run_id bigint NOT NULL REFERENCES payments.job_run(id),
    rows jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(rows) = 'array'),
    built_at timestamptz,
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    PRIMARY KEY (kind, day),
    CHECK ((state = 'complete') = (built_at IS NOT NULL))
);

CREATE INDEX report_snapshot_complete ON payments.report_snapshot (kind, day DESC)
    WHERE state = 'complete';

ALTER TABLE payments.report_snapshot OWNER TO civiclevy_owner;
REVOKE ALL ON payments.report_snapshot FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT, UPDATE ON payments.report_snapshot TO civiclevy_payments_runtime;
REVOKE DELETE, TRUNCATE ON payments.report_snapshot FROM civiclevy_payments_runtime;

-- +goose StatementBegin
CREATE FUNCTION payments.report_snapshot_protect() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'report_snapshot rows cannot be deleted';
    END IF;
    IF OLD.state = 'complete' THEN
        RAISE EXCEPTION 'a complete report_snapshot is immutable';
    END IF;
    IF NEW.kind IS DISTINCT FROM OLD.kind
       OR NEW.day IS DISTINCT FROM OLD.day
       OR NEW.pack_version IS DISTINCT FROM OLD.pack_version THEN
        RAISE EXCEPTION 'a report_snapshot may only move from building to complete';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION payments.report_snapshot_protect() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION payments.report_snapshot_protect()
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT EXECUTE ON FUNCTION payments.report_snapshot_protect() TO civiclevy_payments_runtime;

CREATE TRIGGER report_snapshot_protect_trigger
    BEFORE UPDATE OR DELETE ON payments.report_snapshot
    FOR EACH ROW EXECUTE FUNCTION payments.report_snapshot_protect();

-- +goose Down
DROP TRIGGER report_snapshot_protect_trigger ON payments.report_snapshot;
DROP FUNCTION payments.report_snapshot_protect();
DROP TABLE payments.report_snapshot;
