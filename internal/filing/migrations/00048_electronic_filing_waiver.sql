-- +goose Up
-- An approved electronic filing waiver lets one counter receipt pass the
-- mandatory electronic filing gate for one taxpayer, return type and period.
-- It is consumed by the paper receipt that uses it and cannot be used again.
CREATE TABLE filing.electronic_filing_waiver (
    request                text        PRIMARY KEY REFERENCES filing.request(reference),
    obligation             text        NOT NULL REFERENCES filing.obligation(reference),
    registration_reference text        NOT NULL CHECK (length(registration_reference) > 0),
    taxpayer_reference     text        NOT NULL CHECK (length(taxpayer_reference) > 0),
    return_type            text        NOT NULL CHECK (length(return_type) > 0),
    period_start           text        NOT NULL CHECK (period_start ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'),
    approved_at            timestamptz NOT NULL,
    used_at                timestamptz,
    used_document          text        NOT NULL DEFAULT '',
    CONSTRAINT electronic_filing_waiver_use_check CHECK (
        (used_at IS NULL AND used_document = '')
        OR (used_at IS NOT NULL AND length(used_document) > 0)
    )
);
ALTER TABLE filing.electronic_filing_waiver OWNER TO civiclevy_owner;

CREATE INDEX electronic_filing_waiver_obligation_idx
    ON filing.electronic_filing_waiver (obligation, used_at);

REVOKE ALL ON filing.electronic_filing_waiver FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE ON filing.electronic_filing_waiver TO civiclevy_filing_runtime;

-- +goose Down
DROP INDEX filing.electronic_filing_waiver_obligation_idx;
DROP TABLE filing.electronic_filing_waiver;
