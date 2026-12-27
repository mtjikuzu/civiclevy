-- +goose Up
-- A receipt keeps the period it was earmarked for and why an earmark was not applied.
ALTER TABLE accounting.receipt
    ADD COLUMN period_start date,
    ADD COLUMN period_end date,
    ADD COLUMN earmark_result text,
    ADD CONSTRAINT receipt_period_pair CHECK ((period_start IS NULL) = (period_end IS NULL)),
    ADD CONSTRAINT receipt_period_range CHECK (period_start IS NULL OR period_end > period_start),
    ADD CONSTRAINT receipt_earmark_result CHECK (earmark_result IS NULL
        OR earmark_result IN ('earmark_applied', 'earmark_not_found', 'earmarking_disabled'));

-- +goose Down
ALTER TABLE accounting.receipt
    DROP COLUMN earmark_result,
    DROP COLUMN period_end,
    DROP COLUMN period_start;
