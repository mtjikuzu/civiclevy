-- +goose Up
ALTER TABLE transfer_case DROP CONSTRAINT transfer_case_trigger_source_check,
    ADD CONSTRAINT transfer_case_trigger_source_check CHECK (trigger_source IN (
        'relocation', 'officer_segment_change', 'strategic_sector_promotion',
        'strategic_sector_demotion', 'segmentation'
    ));

-- Only the current recommendation is actionable. Keep it while verification
-- or a competing reservation prevents delivery. Decisions remain immutable.
CREATE TABLE segmentation_transfer (
    taxpayer text PRIMARY KEY REFERENCES taxpayer(reference),
    boundary text NOT NULL CHECK (boundary <> ''),
    target text NOT NULL CHECK (target <> ''),
    size text NOT NULL CHECK (size <> ''),
    source_key text NOT NULL UNIQUE CHECK (source_key <> '')
);

-- +goose Down
DROP TABLE segmentation_transfer;
ALTER TABLE transfer_case DROP CONSTRAINT transfer_case_trigger_source_check,
    ADD CONSTRAINT transfer_case_trigger_source_check CHECK (trigger_source IN (
        'relocation', 'officer_segment_change', 'strategic_sector_promotion',
        'strategic_sector_demotion'
    ));
