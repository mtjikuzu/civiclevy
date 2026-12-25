-- +goose Up
-- A later post-filing run over an unchanged finding must not duplicate it, but
-- a reconciliation finding may update its detail when a standing monthly
-- return changes. Identity, reason and visibility stay immutable.
GRANT UPDATE (detail) ON filing.post_filing_finding TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION filing.post_filing_finding_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF TG_OP = 'UPDATE'
       AND NEW."return" = OLD."return"
       AND NEW.version_no = OLD.version_no
       AND NEW.rule = OLD.rule
       AND NEW.reason = OLD.reason
       AND NEW.visibility = OLD.visibility THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'post_filing_finding is append-only';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.post_filing_finding_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.post_filing_finding_append_only() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

-- +goose Down
REVOKE UPDATE (detail) ON filing.post_filing_finding FROM civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION filing.post_filing_finding_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'post_filing_finding is append-only';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.post_filing_finding_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.post_filing_finding_append_only() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
