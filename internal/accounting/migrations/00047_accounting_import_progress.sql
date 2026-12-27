-- +goose Up
-- Cutover progress for replaying the simulation's acknowledged handoffs into
-- the real journal. One row records the last imported handoff and journal
-- reference watermark, the committed counts and the import state.
CREATE TABLE accounting.import_progress (
    singleton         boolean     PRIMARY KEY DEFAULT true CHECK (singleton),
    handoff_reference text        NOT NULL DEFAULT '',
    journal_reference text        NOT NULL DEFAULT '',
    handoffs_imported bigint      NOT NULL DEFAULT 0 CHECK (handoffs_imported >= 0),
    entries_imported  bigint      NOT NULL DEFAULT 0 CHECK (entries_imported >= 0),
    state             text        NOT NULL DEFAULT 'pending'
                        CHECK (state IN ('pending', 'running', 'stopped', 'finished')),
    revision          integer     NOT NULL DEFAULT 1 CHECK (revision > 0)
);

ALTER TABLE accounting.import_progress OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.import_progress FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT, UPDATE ON accounting.import_progress TO civiclevy_accounting_runtime;

CREATE INDEX handoff_acknowledgement_order_idx ON accounting.handoff_acknowledgement
    (acknowledged_at, length(journal_reference), journal_reference);

-- +goose Down
DROP INDEX accounting.handoff_acknowledgement_order_idx;
DROP TABLE accounting.import_progress;
