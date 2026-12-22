-- +goose Up
ALTER TABLE segmentation_decision ADD COLUMN comparisons jsonb
    CHECK (jsonb_typeof(comparisons) = 'array');

-- Current trusted inputs, separate from applicant-editable declarations.
-- Each classification snapshots its comparisons on the immutable decision.
CREATE TABLE segmentation_assessment (
    party text PRIMARY KEY REFERENCES party(reference),
    assessed_turnover numeric CHECK (assessed_turnover >= 0),
    tax_paid numeric CHECK (tax_paid >= 0),
    CHECK (assessed_turnover IS NOT NULL OR tax_paid IS NOT NULL)
);

-- +goose Down
DROP TABLE segmentation_assessment;
ALTER TABLE segmentation_decision DROP COLUMN comparisons;
