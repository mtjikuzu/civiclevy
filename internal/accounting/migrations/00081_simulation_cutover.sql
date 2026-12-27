-- +goose Up
-- Drain earlier writers and hold new ones behind the check and REVOKE in
-- the same transaction. The real journal still uses journal_reference_seq.
LOCK TABLE accounting.journal, accounting.handoff_acknowledgement,
    accounting.import_progress IN SHARE MODE;

-- +goose StatementBegin
DO $$
BEGIN
    -- A fresh installation has neither progress nor simulated evidence.
    IF EXISTS (SELECT FROM accounting.import_progress WHERE state <> 'finished') THEN
        RAISE EXCEPTION 'accounting import incomplete: finish the import before cutover';
    END IF;

    -- The last successful comparison may predate a late acknowledgement.
    -- Match both sides of every handoff, including reversals in a replacement.
    IF EXISTS (
        SELECT FROM accounting.journal s
        FULL JOIN accounting.handoff_acknowledgement a USING (source, handoff_reference)
        LEFT JOIN accounting.instruction i
          ON i.source = a.source AND i.message = 'liability_handoff_requested'
         AND i.reference = a.handoff_reference AND i.content_sha256 = a.request_digest
        LEFT JOIN accounting.ledger_journal j
          ON j.id = i.journal_id AND j.journal_reference = a.journal_reference
        LEFT JOIN accounting.ledger_entry e
          ON e.journal_id = j.id AND e.source = s.source
         AND e.kind = CASE s.kind WHEN 'post' THEN 'assessment' ELSE 'assessment_reversal' END
         AND e.business_reference = s.business_reference
        WHERE e.id IS NULL OR NOT (a.business_references ? s.business_reference)
           OR NOT EXISTS (SELECT FROM accounting.import_progress WHERE state = 'finished')
    ) THEN
        RAISE EXCEPTION 'accounting import incomplete: simulated evidence lacks a checked ledger entry';
    END IF;
END;
$$;
-- +goose StatementEnd

REVOKE INSERT ON accounting.journal, accounting.handoff_acknowledgement
    FROM civiclevy_accounting_runtime;

-- +goose Down
-- Reopening the simulation could fork journal history. Roll forward only.
SELECT 1;
