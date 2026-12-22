-- +goose Up
-- A scheduled approval survives daily changes between cleared and blocked.
-- Rejection and withdrawal record the closing actor instead.
ALTER TABLE suspension_case
    ADD CONSTRAINT suspension_independent_approval CHECK (
        state IN ('executed', 'rejected', 'withdrawn') OR length(final_checker) = 0 OR
        (final_checker <> supervisor AND start_date IS NOT NULL)
    );

-- +goose Down
ALTER TABLE suspension_case DROP CONSTRAINT suspension_independent_approval;
