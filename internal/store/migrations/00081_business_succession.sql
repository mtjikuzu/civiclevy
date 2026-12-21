-- +goose Up
CREATE TABLE business_succession (
    reference text PRIMARY KEY,
    predecessor text NOT NULL UNIQUE REFERENCES taxpayer(reference),
    successor text NOT NULL REFERENCES taxpayer(reference) CHECK (successor <> predecessor),
    predecessor_tin text NOT NULL,
    predecessor_name text NOT NULL,
    type_reference text NOT NULL REFERENCES type_registration(reference),
    kind text NOT NULL CHECK (kind IN ('acquisition', 'merger')),
    transaction_date date NOT NULL,
    value numeric NOT NULL CHECK (value >= 0),
    supporting_reference text NOT NULL CHECK (length(btrim(supporting_reference)) > 0),
    pack_version text NOT NULL,
    maker text NOT NULL,
    recorded_at timestamptz NOT NULL,
    revision integer NOT NULL DEFAULT 1,
    decided_by text CHECK (decided_by <> maker),
    approved_at timestamptz,
    CHECK ((revision = 1 AND decided_by IS NULL AND approved_at IS NULL) OR
           (revision = 2 AND decided_by IS NOT NULL AND approved_at IS NOT NULL)),
    UNIQUE (reference, predecessor)
);

-- +goose StatementBegin
CREATE FUNCTION guard_succession() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' OR OLD.decided_by IS NOT NULL OR NEW.revision <> 2 OR
       (to_jsonb(OLD) - ARRAY['revision','decided_by','approved_at']) <>
       (to_jsonb(NEW) - ARRAY['revision','decided_by','approved_at']) THEN
        RAISE EXCEPTION 'succession details are permanent';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER immutable_succession BEFORE UPDATE OR DELETE ON business_succession
    FOR EACH ROW EXECUTE FUNCTION guard_succession();

ALTER TABLE taxpayer DROP CONSTRAINT taxpayer_status_check,
    ADD COLUMN taken_over_by text,
    ADD FOREIGN KEY (taken_over_by, reference) REFERENCES business_succession(reference, predecessor),
    ADD CONSTRAINT taxpayer_status_check CHECK (
        status IN ('active','dormant','suspended','deregistered','deceased')
        OR (status = 'merged' AND taken_over_by IS NOT NULL)
    );

-- +goose StatementBegin
CREATE FUNCTION guard_takeover() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    merged_status CONSTANT text := 'merged';
BEGIN
    IF OLD.status = merged_status OR
       (OLD.taken_over_by IS NOT NULL AND OLD.taken_over_by IS DISTINCT FROM NEW.taken_over_by) THEN
        RAISE EXCEPTION 'takeover is permanent';
    END IF;
    IF NEW.taken_over_by IS NOT NULL AND NOT EXISTS (
        SELECT FROM business_succession WHERE reference = NEW.taken_over_by
          AND decided_by IS NOT NULL AND (kind = 'merger') = (NEW.status = merged_status)
    ) THEN
        RAISE EXCEPTION 'approved succession required';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER permanent_takeover BEFORE UPDATE ON taxpayer
    FOR EACH ROW EXECUTE FUNCTION guard_takeover();

-- +goose Down
DROP TRIGGER permanent_takeover ON taxpayer;
DROP FUNCTION guard_takeover();
ALTER TABLE taxpayer DROP CONSTRAINT taxpayer_status_check,
    DROP COLUMN taken_over_by,
    ADD CONSTRAINT taxpayer_status_check CHECK (status IN ('active','dormant','suspended','deregistered','deceased'));
DROP TABLE business_succession;
DROP FUNCTION guard_succession();
