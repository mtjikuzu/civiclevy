-- +goose Up
-- A capture officer who rejects an allocated paper batch is permanently
-- excluded from automatic reallocation of that batch. Each rejection records
-- the officer and the reason once.
CREATE TABLE filing.paper_batch_exclusion (
    batch   text NOT NULL REFERENCES filing.paper_batch(reference),
    officer text NOT NULL CHECK (length(officer) > 0),
    reason  text NOT NULL CHECK (length(btrim(reason)) > 0),
    PRIMARY KEY (batch, officer)
);
ALTER TABLE filing.paper_batch_exclusion OWNER TO civiclevy_owner;

CREATE INDEX paper_batch_exclusion_officer_idx
    ON filing.paper_batch_exclusion (officer);

REVOKE ALL ON filing.paper_batch_exclusion FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.paper_batch_exclusion TO civiclevy_filing_runtime;

-- +goose Down
DROP INDEX filing.paper_batch_exclusion_officer_idx;
DROP TABLE filing.paper_batch_exclusion;
