-- +goose Up
ALTER TABLE accounting.request
    ADD COLUMN locks_taxpayer boolean NOT NULL DEFAULT false;

UPDATE accounting.request SET locks_taxpayer = true
    WHERE taxpayer_reference IS NOT NULL
      AND kind IN ('credit_reallocation', 'adjustment', 'reversal', 'penalty', 'waiver',
                   'write_off', 'suspense_clearance', 'refund', 'set_off');

GRANT INSERT (locks_taxpayer) ON accounting.request TO civiclevy_accounting_runtime;

-- Invariant 9: a taxpayer has at most one open root request that holds the
-- journal lock. A system-spawned child does not count, and drafts have not
-- been submitted yet so they do not hold the lock.
CREATE UNIQUE INDEX one_open_journal_per_taxpayer
    ON accounting.request (taxpayer_reference)
    WHERE parent_request_id IS NULL
      AND taxpayer_reference IS NOT NULL
      AND locks_taxpayer
      AND state IN ('pending_approval', 'sent_back', 'approved');

-- +goose Down
DROP INDEX accounting.one_open_journal_per_taxpayer;
REVOKE INSERT (locks_taxpayer) ON accounting.request FROM civiclevy_accounting_runtime;
ALTER TABLE accounting.request DROP COLUMN locks_taxpayer;
