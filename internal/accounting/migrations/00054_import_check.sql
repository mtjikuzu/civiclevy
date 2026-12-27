-- +goose Up
-- Keep the closing snapshot with the watermark. The simulation may continue
-- to acknowledge new handoffs while an operator reads this report.
ALTER TABLE accounting.import_progress
    DROP CONSTRAINT import_progress_state_check,
    ADD CONSTRAINT import_progress_state_check
        CHECK (state IN ('pending', 'running', 'stopped', 'finished', 'import_mismatch')),
    ADD COLUMN simulated_handoffs bigint NOT NULL DEFAULT 0 CHECK (simulated_handoffs >= 0),
    ADD COLUMN simulated_entries bigint NOT NULL DEFAULT 0 CHECK (simulated_entries >= 0),
    ADD COLUMN simulated_acknowledgements bigint NOT NULL DEFAULT 0 CHECK (simulated_acknowledgements >= 0),
    ADD COLUMN real_handoffs bigint NOT NULL DEFAULT 0 CHECK (real_handoffs >= 0),
    ADD COLUMN real_entries bigint NOT NULL DEFAULT 0 CHECK (real_entries >= 0),
    ADD COLUMN real_acknowledgements bigint NOT NULL DEFAULT 0 CHECK (real_acknowledgements >= 0),
    ADD COLUMN mismatch_business_reference text NOT NULL DEFAULT '',
    ADD CONSTRAINT import_progress_mismatch_check
        CHECK ((state = 'import_mismatch') = (mismatch_business_reference <> ''));

-- Runs completed before the closing check was introduced need a checked pass.
UPDATE accounting.import_progress SET state = 'pending', revision = revision + 1 WHERE state = 'finished';

-- +goose Down
UPDATE accounting.import_progress SET state = 'stopped' WHERE state = 'import_mismatch';
ALTER TABLE accounting.import_progress
    DROP CONSTRAINT import_progress_mismatch_check,
    DROP COLUMN mismatch_business_reference,
    DROP COLUMN real_acknowledgements,
    DROP COLUMN real_entries,
    DROP COLUMN real_handoffs,
    DROP COLUMN simulated_acknowledgements,
    DROP COLUMN simulated_entries,
    DROP COLUMN simulated_handoffs,
    DROP CONSTRAINT import_progress_state_check,
    ADD CONSTRAINT import_progress_state_check CHECK (state IN ('pending', 'running', 'stopped', 'finished'));
