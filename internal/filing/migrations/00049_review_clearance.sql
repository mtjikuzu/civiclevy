-- +goose Up
-- Review flags are named values on obligations and returns. Every clearance is
-- an append-only history row naming the officer, the reason and any linked
-- return.
ALTER TABLE filing.obligation
    ADD COLUMN review_flagged_at timestamptz;

ALTER TABLE filing.tax_return
    ADD COLUMN review_flagged_at timestamptz;

ALTER TABLE filing.tax_return ALTER COLUMN review_flag DROP DEFAULT;
ALTER TABLE filing.tax_return
    ALTER COLUMN review_flag TYPE text
    USING (CASE WHEN review_flag THEN '' ELSE '' END);
ALTER TABLE filing.tax_return ALTER COLUMN review_flag SET DEFAULT '';

CREATE TABLE filing.review_clearance (
    id                bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    subject_kind      text        NOT NULL CHECK (subject_kind IN ('obligation', 'return')),
    subject_reference text        NOT NULL CHECK (length(subject_reference) > 0),
    flag              text        NOT NULL CHECK (length(flag) > 0),
    reason            text        NOT NULL CHECK (length(reason) > 0),
    linked_return     text        NOT NULL DEFAULT '',
    actor             text        NOT NULL CHECK (length(actor) > 0),
    recorded_at       timestamptz NOT NULL
);
ALTER TABLE filing.review_clearance OWNER TO civiclevy_owner;
ALTER SEQUENCE filing.review_clearance_id_seq OWNER TO civiclevy_owner;

REVOKE ALL ON filing.review_clearance FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
REVOKE ALL ON SEQUENCE filing.review_clearance_id_seq FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.review_clearance TO civiclevy_filing_runtime;
GRANT USAGE, SELECT ON SEQUENCE filing.review_clearance_id_seq TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE FUNCTION filing.review_clearance_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'review_clearance is append-only';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.review_clearance_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.review_clearance_append_only()
    FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER review_clearance_no_mutation
    BEFORE UPDATE OR DELETE ON filing.review_clearance
    FOR EACH ROW EXECUTE FUNCTION filing.review_clearance_append_only();

-- +goose Down
DROP TRIGGER review_clearance_no_mutation ON filing.review_clearance;
DROP FUNCTION filing.review_clearance_append_only();
DROP TABLE filing.review_clearance;
ALTER TABLE filing.tax_return ALTER COLUMN review_flag DROP DEFAULT;
ALTER TABLE filing.tax_return
    ALTER COLUMN review_flag TYPE boolean
    USING (review_flag <> '');
ALTER TABLE filing.tax_return ALTER COLUMN review_flag SET DEFAULT false;
ALTER TABLE filing.tax_return DROP COLUMN review_flagged_at;
ALTER TABLE filing.obligation DROP COLUMN review_flagged_at;
