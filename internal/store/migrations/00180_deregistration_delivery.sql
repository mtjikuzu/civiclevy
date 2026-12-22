-- +goose Up
-- Backfill existing cases in causal order, including equal timestamps.
ALTER TABLE deregistration_filing_instruction ADD COLUMN position bigint;
WITH ordered AS (
    SELECT reference, row_number() OVER (
        ORDER BY created_at, case_ref, instruction = 'restore'
    ) AS seq FROM deregistration_filing_instruction
)
UPDATE deregistration_filing_instruction i SET position = ordered.seq
FROM ordered WHERE i.reference = ordered.reference;
ALTER TABLE deregistration_filing_instruction
    ALTER COLUMN position SET NOT NULL,
    ALTER COLUMN position ADD GENERATED ALWAYS AS IDENTITY,
    ADD COLUMN delivered_at timestamptz;
SELECT setval(pg_get_serial_sequence('deregistration_filing_instruction','position'),
    COALESCE(max(position),0)+1,false) FROM deregistration_filing_instruction;
CREATE INDEX deregistration_filing_pending ON deregistration_filing_instruction(position)
    WHERE delivered_at IS NULL;

-- +goose Down
ALTER TABLE deregistration_filing_instruction DROP COLUMN position, DROP COLUMN delivered_at;
