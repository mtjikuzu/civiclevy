-- +goose Up
-- Allow authority-driven demotions alongside promotions as a transfer trigger.
ALTER TABLE transfer_case
    DROP CONSTRAINT transfer_case_trigger_source_check;
ALTER TABLE transfer_case
    ADD CONSTRAINT transfer_case_trigger_source_check CHECK (
        trigger_source IN ('relocation', 'officer_segment_change', 'strategic_sector_promotion')
        OR trigger_source = 'strategic_sector_demotion'
    );

-- +goose Down
ALTER TABLE transfer_case
    DROP CONSTRAINT transfer_case_trigger_source_check;
UPDATE transfer_case
SET trigger_source = replace(trigger_source, '_demotion', '_promotion')
WHERE trigger_source = 'strategic_sector_demotion';
ALTER TABLE transfer_case
    ADD CONSTRAINT transfer_case_trigger_source_check CHECK (trigger_source IN (
        'relocation', 'officer_segment_change', 'strategic_sector_promotion'
    ));
