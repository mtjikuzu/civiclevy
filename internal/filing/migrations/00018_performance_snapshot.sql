-- +goose Up
-- Filing's own performance snapshots. A snapshot is built off the request
-- path for one reporting period from a frozen cutoff; readers only ever see
-- snapshots marked complete. Rows are append-only and hold exact numerator
-- and denominator counts per tax type, segment and measure.
CREATE TABLE filing.performance_snapshot (
    id        bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    period    text        NOT NULL CHECK (period ~ '^[0-9]{4}-Q[1-4]$'),
    cutoff    timestamptz NOT NULL,
    built_at  timestamptz NOT NULL,
    complete  boolean     NOT NULL DEFAULT false,
    CONSTRAINT performance_snapshot_id_period_key UNIQUE (id, period)
);
ALTER TABLE filing.performance_snapshot OWNER TO civiclevy_owner;
ALTER SEQUENCE filing.performance_snapshot_id_seq OWNER TO civiclevy_owner;

CREATE INDEX performance_snapshot_latest_idx
    ON filing.performance_snapshot (period, complete, cutoff DESC, built_at DESC, id DESC);

REVOKE ALL ON filing.performance_snapshot FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
REVOKE ALL ON SEQUENCE filing.performance_snapshot_id_seq FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.performance_snapshot TO civiclevy_filing_runtime;
GRANT USAGE, SELECT ON SEQUENCE filing.performance_snapshot_id_seq TO civiclevy_filing_runtime;

CREATE TABLE filing.performance_snapshot_row (
    snapshot    bigint NOT NULL,
    period      text   NOT NULL CHECK (period ~ '^[0-9]{4}-Q[1-4]$'),
    tax_type    text   NOT NULL CHECK (length(tax_type) > 0),
    segment     text   NOT NULL DEFAULT '',
    measure     text   NOT NULL CHECK (measure IN (
                    'obligations_due', 'filed_on_time', 'filed_late', 'unfiled',
                    'filed_electronically', 'nil', 'chronic_nil_registrations',
                    'auto_corrected', 'deemed', 'deemed_replaced')),
    numerator   bigint NOT NULL CHECK (numerator >= 0),
    denominator bigint NOT NULL CHECK (denominator >= 0),
    PRIMARY KEY (snapshot, period, tax_type, segment, measure),
    CONSTRAINT performance_snapshot_row_snapshot_fk
        FOREIGN KEY (snapshot, period)
        REFERENCES filing.performance_snapshot (id, period) ON DELETE CASCADE,
    CONSTRAINT performance_snapshot_row_ratio_check CHECK (numerator <= denominator)
);
ALTER TABLE filing.performance_snapshot_row OWNER TO civiclevy_owner;

REVOKE ALL ON filing.performance_snapshot_row FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.performance_snapshot_row TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE FUNCTION filing.performance_snapshot_protect() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'performance_snapshot rows cannot be deleted';
    END IF;
    IF OLD.complete THEN
        RAISE EXCEPTION 'a complete performance_snapshot is immutable';
    END IF;
    IF NEW.id IS DISTINCT FROM OLD.id
       OR NEW.period IS DISTINCT FROM OLD.period
       OR NEW.cutoff IS DISTINCT FROM OLD.cutoff
       OR NEW.built_at IS DISTINCT FROM OLD.built_at
       OR NEW.complete IS NOT TRUE THEN
        RAISE EXCEPTION 'a performance_snapshot may only be marked complete';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.performance_snapshot_protect() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.performance_snapshot_protect() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER performance_snapshot_protect_trigger
    BEFORE UPDATE OR DELETE ON filing.performance_snapshot
    FOR EACH ROW EXECUTE FUNCTION filing.performance_snapshot_protect();

-- +goose StatementBegin
CREATE FUNCTION filing.performance_snapshot_row_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    parent_complete boolean;
BEGIN
    IF TG_OP <> 'INSERT' THEN
        RAISE EXCEPTION 'performance_snapshot_row is append-only';
    END IF;
    SELECT complete INTO parent_complete
      FROM filing.performance_snapshot WHERE id = NEW.snapshot;
    IF parent_complete IS NULL THEN
        RAISE EXCEPTION 'performance_snapshot % does not exist', NEW.snapshot;
    END IF;
    IF parent_complete THEN
        RAISE EXCEPTION 'cannot add rows to a complete performance_snapshot';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.performance_snapshot_row_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.performance_snapshot_row_append_only() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER performance_snapshot_row_append_only_trigger
    BEFORE INSERT OR UPDATE OR DELETE ON filing.performance_snapshot_row
    FOR EACH ROW EXECUTE FUNCTION filing.performance_snapshot_row_append_only();

-- +goose Down
DROP TRIGGER performance_snapshot_row_append_only_trigger ON filing.performance_snapshot_row;
DROP FUNCTION filing.performance_snapshot_row_append_only();
DROP TRIGGER performance_snapshot_protect_trigger ON filing.performance_snapshot;
DROP FUNCTION filing.performance_snapshot_protect();
DROP TABLE filing.performance_snapshot_row;
DROP INDEX performance_snapshot_latest_idx;
DROP TABLE filing.performance_snapshot;
