-- +goose Up
-- Preserve the exact UTF-8 JSON bytes used to compute each digest.
CREATE TABLE accounting.fiscal_year_close (
    fiscal_year integer PRIMARY KEY CHECK (fiscal_year BETWEEN 1 AND 9999),
    last_period text NOT NULL UNIQUE REFERENCES accounting.accounting_period(period),
    request_id bigint NOT NULL UNIQUE REFERENCES accounting.request(id),
    stage text NOT NULL DEFAULT 'pre_close',
    revision integer NOT NULL DEFAULT 1,
    pre_close bytea NOT NULL,
    pre_close_sha256 bytea GENERATED ALWAYS AS (sha256(pre_close)) STORED,
    adjusted bytea,
    adjusted_sha256 bytea GENERATED ALWAYS AS (sha256(adjusted)) STORED,
    closing_journal_id bigint UNIQUE REFERENCES accounting.ledger_journal(id),
    CHECK ((stage = 'pre_close' AND revision = 1 AND adjusted IS NULL)
        OR (stage = 'adjusting' AND revision = 2 AND adjusted IS NULL)
        OR (stage = 'adjusted' AND revision = 3 AND adjusted IS NOT NULL))
);
ALTER TABLE accounting.fiscal_year_close OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.fiscal_year_close FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT (fiscal_year, last_period, request_id, pre_close),
    UPDATE (stage, revision, adjusted) ON accounting.fiscal_year_close TO civiclevy_accounting_runtime;

CREATE TRIGGER year_close_forward_only BEFORE UPDATE ON accounting.fiscal_year_close
    FOR EACH ROW WHEN (NEW.revision <> OLD.revision + 1)
    EXECUTE FUNCTION accounting.reject_journal_mutation();

-- +goose Down
DROP TABLE accounting.fiscal_year_close;
