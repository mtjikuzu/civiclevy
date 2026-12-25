-- +goose Up
-- A pre-populated paper form issued for one obligation. The first print moves
-- it from created to issued; filing the obligation by any channel moves it to
-- filed. Every print is audited in print_event and counted on this row.
CREATE TABLE filing.prepopulated_return (
    reference     text        PRIMARY KEY CHECK (length(reference) > 0),
    obligation    text        NOT NULL UNIQUE REFERENCES filing.obligation(reference),
    state         text        NOT NULL DEFAULT 'created' CHECK (state IN ('created', 'issued', 'filed')),
    barcode_token text        NOT NULL UNIQUE CHECK (length(barcode_token) > 0),
    print_count   integer     NOT NULL DEFAULT 0 CHECK (print_count >= 0)
);
ALTER TABLE filing.prepopulated_return OWNER TO civiclevy_owner;

REVOKE ALL ON filing.prepopulated_return FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE ON filing.prepopulated_return TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE FUNCTION filing.obligation_mark_prepopulated_filed() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    UPDATE filing.prepopulated_return
       SET state = 'filed'
     WHERE obligation = NEW.reference
       AND state <> 'filed';
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.obligation_mark_prepopulated_filed() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.obligation_mark_prepopulated_filed() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER obligation_mark_prepopulated_filed
    AFTER UPDATE OF state ON filing.obligation
    FOR EACH ROW
    WHEN (NEW.state = 'filed' AND OLD.state IS DISTINCT FROM 'filed')
    EXECUTE FUNCTION filing.obligation_mark_prepopulated_filed();

-- +goose Down
DROP TRIGGER obligation_mark_prepopulated_filed ON filing.obligation;
DROP FUNCTION filing.obligation_mark_prepopulated_filed();
DROP TABLE filing.prepopulated_return;
