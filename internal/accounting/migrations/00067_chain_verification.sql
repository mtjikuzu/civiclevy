-- +goose Up
-- One row per chain or closed month. A run pins its inputs before processing
-- any items. Next time only changed revisions and the monthly sweep move on.
CREATE TABLE accounting.verification_target (
    subject text PRIMARY KEY,
    run_id bigint NOT NULL REFERENCES accounting.job_run(id),
    account_id bigint,
    revision integer,
    CHECK ((account_id IS NULL) = (revision IS NULL)),
    CHECK (account_id >= 0 AND revision >= 0)
);
CREATE INDEX verification_target_run ON accounting.verification_target (run_id, subject);
ALTER TABLE accounting.verification_target OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.verification_target FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT, UPDATE (run_id, revision)
    ON accounting.verification_target TO civiclevy_accounting_runtime;

-- A failed integrity check has no monetary amounts.
ALTER TABLE accounting.reconciliation_difference
    ALTER COLUMN expected_minor DROP NOT NULL,
    ALTER COLUMN found_minor DROP NOT NULL,
    ADD CONSTRAINT reconciliation_figures CHECK (
        CASE WHEN stream IN ('account_chain','period_seal')
             THEN expected_minor IS NULL AND found_minor IS NULL
             ELSE expected_minor IS NOT NULL AND found_minor IS NOT NULL END
    );

-- +goose Down
ALTER TABLE accounting.reconciliation_difference
    DROP CONSTRAINT reconciliation_figures,
    ALTER COLUMN expected_minor SET NOT NULL,
    ALTER COLUMN found_minor SET NOT NULL;
DROP TABLE accounting.verification_target;
