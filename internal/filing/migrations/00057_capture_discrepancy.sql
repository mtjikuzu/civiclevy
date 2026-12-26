-- +goose Up
-- Attempts are immutable. A resolution overrides just this pointer, once.
-- JSON null denotes a blank box. SQL NULL means no decision yet.
CREATE TABLE filing.capture_discrepancy (
    id             text PRIMARY KEY DEFAULT gen_random_uuid()::text,
    document       text NOT NULL REFERENCES filing.paper_document(reference),
    pointer        text NOT NULL,
    pass1_value    jsonb NOT NULL,
    pass2_value    jsonb NOT NULL,
    resolved_value jsonb,
    resolved_by    text,
    resolved_at    timestamptz,
    revision       integer NOT NULL DEFAULT 1,
    UNIQUE (document, pointer),
    CHECK (pass1_value <> pass2_value),
    CHECK ((revision = 1 AND resolved_value IS NULL AND resolved_by IS NULL AND resolved_at IS NULL)
        OR (revision = 2 AND resolved_value IS NOT NULL AND resolved_by IS NOT NULL
            AND resolved_by <> '' AND resolved_at IS NOT NULL))
);
ALTER TABLE filing.capture_discrepancy OWNER TO civiclevy_owner;
REVOKE ALL ON filing.capture_discrepancy FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT (document, pointer, pass1_value, pass2_value),
    UPDATE (resolved_value, resolved_by, resolved_at, revision)
    ON filing.capture_discrepancy TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE FUNCTION filing.check_capture_resolution() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.resolved_by IS NOT NULL OR NEW.resolved_by IS NULL THEN
        RAISE EXCEPTION 'a capture discrepancy can only be resolved once';
    END IF;
    IF EXISTS (SELECT FROM filing.capture_attempt
               WHERE document = OLD.document AND officer = NEW.resolved_by) THEN
        RAISE EXCEPTION 'capture officers cannot resolve their own passes';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.check_capture_resolution() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.check_capture_resolution() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
CREATE TRIGGER check_capture_resolution BEFORE UPDATE ON filing.capture_discrepancy
    FOR EACH ROW EXECUTE FUNCTION filing.check_capture_resolution();

-- Flatten both attempts inside PostgreSQL. The capture path never reads
-- another officer's values. Schedule rows use one-based return pointers.
-- +goose StatementBegin
CREATE FUNCTION filing.capture_differences(doc text)
RETURNS TABLE (pointer text, pass1_value jsonb, pass2_value jsonb)
LANGUAGE sql STABLE AS $$
    WITH attempts AS (
        SELECT pass_no, content FROM filing.capture_attempt WHERE document = doc
    ), cells AS (
        SELECT pass_no, '/fields/' || replace(replace(f.key, '~', '~0'), '/', '~1') AS path, f.value
        FROM attempts, LATERAL jsonb_each(content->'fields') f
        UNION ALL
        SELECT pass_no, '/schedules/' || replace(replace(s.key, '~', '~0'), '/', '~1') || '/rows/' || r.n || '/' || replace(replace(c.key, '~', '~0'), '/', '~1'), c.value
        FROM attempts, LATERAL jsonb_each(content->'schedules') s,
             LATERAL jsonb_array_elements(s.value) WITH ORDINALITY r(row_data, n),
             LATERAL jsonb_each(r.row_data) c
    )
    SELECT path, coalesce(a.value, 'null'), coalesce(b.value, 'null')
    FROM (SELECT path, value FROM cells WHERE pass_no = 1) a
    FULL JOIN (SELECT path, value FROM cells WHERE pass_no = 2) b USING (path)
    WHERE a.value IS DISTINCT FROM b.value;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.capture_differences(text) OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.capture_differences(text) FROM PUBLIC, civiclevy_runtime;
GRANT EXECUTE ON FUNCTION filing.capture_differences(text) TO civiclevy_filing_runtime;

-- Include pairs saved before discrepancy review became available.
INSERT INTO filing.capture_discrepancy (document, pointer, pass1_value, pass2_value)
SELECT d.reference, diff.*
FROM filing.paper_document d
JOIN filing.capture_attempt a ON a.document = d.reference AND a.pass_no = 2
CROSS JOIN LATERAL filing.capture_differences(d.reference) diff
WHERE d.state = 'in_capture' AND d.capture_mode = 'double';

-- +goose Down
DROP FUNCTION filing.capture_differences(text);
DROP TABLE filing.capture_discrepancy;
DROP FUNCTION filing.check_capture_resolution();
