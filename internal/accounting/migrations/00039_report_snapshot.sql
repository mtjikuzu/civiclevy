-- +goose Up
-- Accounting report snapshots. A daily job writes partial rows with state
-- building and marks the snapshot complete when every account is counted.
-- Readers only ever see a complete snapshot.
CREATE TABLE accounting.report_snapshot (
    kind text NOT NULL CHECK (kind ~ '^[a-z][a-z0-9_]*$'),
    cutoff timestamptz NOT NULL,
    state text NOT NULL CHECK (state IN ('building', 'complete')),
    pack_version text NOT NULL CHECK (length(btrim(pack_version)) > 0),
    rows jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(rows) = 'array'),
    built_at timestamptz,
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    PRIMARY KEY (kind, cutoff),
    CHECK ((state = 'complete') = (built_at IS NOT NULL))
);

ALTER TABLE accounting.report_snapshot OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.report_snapshot FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT, UPDATE ON accounting.report_snapshot TO civiclevy_accounting_runtime;
REVOKE DELETE, TRUNCATE ON accounting.report_snapshot FROM civiclevy_accounting_runtime;

-- +goose StatementBegin
CREATE FUNCTION accounting.report_snapshot_protect() RETURNS trigger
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
       OR NEW.cutoff IS DISTINCT FROM OLD.cutoff
       OR NEW.pack_version IS DISTINCT FROM OLD.pack_version THEN
        RAISE EXCEPTION 'a report_snapshot may only move from building to complete';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION accounting.report_snapshot_protect() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION accounting.report_snapshot_protect() FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;

CREATE TRIGGER report_snapshot_protect_trigger
    BEFORE UPDATE OR DELETE ON accounting.report_snapshot
    FOR EACH ROW EXECUTE FUNCTION accounting.report_snapshot_protect();

-- +goose Down
DROP TRIGGER report_snapshot_protect_trigger ON accounting.report_snapshot;
DROP FUNCTION accounting.report_snapshot_protect();
DROP TABLE accounting.report_snapshot;
