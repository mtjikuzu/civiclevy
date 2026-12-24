-- +goose Up
-- Obligation review flags name the condition an officer must clear, and the
-- clipped final period remembers the due date it replaced for restoration.
ALTER TABLE filing.obligation ALTER COLUMN review_flag DROP DEFAULT;
ALTER TABLE filing.obligation
    ALTER COLUMN review_flag TYPE text
    USING CASE WHEN review_flag THEN 'final_period_mismatch' ELSE '' END;
ALTER TABLE filing.obligation ALTER COLUMN review_flag SET DEFAULT '';
ALTER TABLE filing.obligation ADD COLUMN original_due_date text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE filing.obligation DROP COLUMN original_due_date;
ALTER TABLE filing.obligation ALTER COLUMN review_flag DROP DEFAULT;
ALTER TABLE filing.obligation
    ALTER COLUMN review_flag TYPE boolean
    USING review_flag <> '';
ALTER TABLE filing.obligation ALTER COLUMN review_flag SET DEFAULT false;
