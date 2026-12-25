-- +goose Up
-- One immutable correction item per changed line of an auto-corrected return
-- version. Money is integer minor units and difference is original minus
-- corrected. Each row records the pointer, the submitted value, the corrected
-- value and their difference.
CREATE TABLE filing.correction_item (
    "return"      text    NOT NULL,
    version_no    integer NOT NULL CHECK (version_no >= 1),
    pointer       text    NOT NULL CHECK (length(pointer) > 0),
    schedule_ref  text    NOT NULL DEFAULT '',
    original      bigint  NOT NULL,
    corrected     bigint  NOT NULL,
    difference    bigint  NOT NULL,
    PRIMARY KEY ("return", version_no, pointer),
    CONSTRAINT correction_item_version_key FOREIGN KEY ("return", version_no)
        REFERENCES filing.return_version ("return", version_no),
    CONSTRAINT correction_item_difference_check CHECK (difference = original - corrected)
);
ALTER TABLE filing.correction_item OWNER TO civiclevy_owner;

REVOKE ALL ON filing.correction_item FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.correction_item TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE FUNCTION filing.correction_item_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'correction_item is append-only';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.correction_item_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.correction_item_append_only()
    FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER correction_item_no_mutation
    BEFORE UPDATE OR DELETE ON filing.correction_item
    FOR EACH ROW EXECUTE FUNCTION filing.correction_item_append_only();

-- +goose Down
DROP TRIGGER correction_item_no_mutation ON filing.correction_item;
DROP FUNCTION filing.correction_item_append_only();
DROP TABLE filing.correction_item;
