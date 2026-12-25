-- +goose Up
-- One row per submitted schedule entry in declared row order. Rows belong to
-- an immutable return version and are never updated or deleted.
CREATE TABLE filing.return_schedule_row (
    "return"       text        NOT NULL,
    version_no     integer     NOT NULL CHECK (version_no >= 1),
    schedule_code  text        NOT NULL CHECK (length(schedule_code) > 0),
    row_no         integer     NOT NULL CHECK (row_no >= 1),
    row_key        text        NOT NULL CHECK (length(row_key) > 0),
    content        jsonb       NOT NULL CHECK (jsonb_typeof(content) = 'object'),
    PRIMARY KEY ("return", version_no, schedule_code, row_no),
    CONSTRAINT return_schedule_row_version_key FOREIGN KEY ("return", version_no)
        REFERENCES filing.return_version ("return", version_no)
);
ALTER TABLE filing.return_schedule_row OWNER TO civiclevy_owner;

REVOKE ALL ON filing.return_schedule_row FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.return_schedule_row TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE FUNCTION filing.return_schedule_row_immutable() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'return_schedule_row rows are immutable';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.return_schedule_row_immutable() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.return_schedule_row_immutable() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER return_schedule_row_no_mutation
    BEFORE UPDATE OR DELETE ON filing.return_schedule_row
    FOR EACH ROW EXECUTE FUNCTION filing.return_schedule_row_immutable();

-- +goose Down
DROP TRIGGER return_schedule_row_no_mutation ON filing.return_schedule_row;
DROP FUNCTION filing.return_schedule_row_immutable();
DROP TABLE filing.return_schedule_row;
