-- +goose Up
-- Record when a handoff last entered the requested state so officers can see
-- its age and whether it has waited longer than the pack threshold.
ALTER TABLE filing.liability_handoff
    ADD COLUMN requested_at timestamptz;

UPDATE filing.liability_handoff h
SET requested_at = COALESCE(
        (SELECT o.event_time FROM filing.outbox o
         WHERE o.event_id = 'liability-handoff-requested:' || h.reference),
        now())
WHERE requested_at IS NULL;

ALTER TABLE filing.liability_handoff
    ALTER COLUMN requested_at SET DEFAULT now(),
    ALTER COLUMN requested_at SET NOT NULL;

-- +goose Down
ALTER TABLE filing.liability_handoff DROP COLUMN requested_at;
