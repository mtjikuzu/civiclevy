-- +goose Up
-- The estimated content and basis of a deemed assessment draft. One row per
-- request of kind deemed_assessment. The request row pins the subject and
-- state; this row holds the estimates. A baseline return and version are set
-- only when the draft is based on a standing prior period.
CREATE TABLE filing.deemed_assessment (
    request           text        PRIMARY KEY REFERENCES filing.request(reference),
    obligation        text        NOT NULL REFERENCES filing.obligation(reference),
    basis             text        NOT NULL CHECK (basis IN ('prior_period', 'manual_estimate')),
    baseline_return   text        NOT NULL DEFAULT '',
    baseline_version  integer     NOT NULL DEFAULT 0 CHECK (baseline_version >= 0),
    content           jsonb       NOT NULL CHECK (jsonb_typeof(content) = 'object'),
    resulting_version integer     NOT NULL DEFAULT 0 CHECK (resulting_version >= 0),
    CONSTRAINT deemed_assessment_baseline_check CHECK (
        (length(baseline_return) = 0 AND baseline_version = 0)
        OR (length(baseline_return) > 0 AND baseline_version >= 1)
    )
);
ALTER TABLE filing.deemed_assessment OWNER TO civiclevy_owner;

CREATE INDEX deemed_assessment_obligation_idx
    ON filing.deemed_assessment (obligation);

REVOKE ALL ON filing.deemed_assessment FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.deemed_assessment TO civiclevy_filing_runtime;

-- +goose Down
DROP INDEX filing.deemed_assessment_obligation_idx;
DROP TABLE filing.deemed_assessment;
