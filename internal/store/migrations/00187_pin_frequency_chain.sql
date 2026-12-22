-- +goose Up
-- Open pre-upgrade cases followed this single route. Preserve their original
-- guard and statutory approver without consulting a later pack.
UPDATE vat_frequency_change
SET guard = jsonb_set(guard, '{chain}', jsonb_build_array(
    jsonb_build_object('role', 'supervisor', 'minimum', 1),
    jsonb_build_object('role', guard->>'outcome', 'minimum', 1)
))
WHERE state IN ('pending', 'returned', 'commissioner_escalation')
  AND NOT (guard ? 'chain');

-- +goose Down
-- The older reader ignores additional guard fields. Retain the pinned evidence.
SELECT 1;
