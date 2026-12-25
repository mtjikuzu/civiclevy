-- +goose Up
-- The shared notice receiver now records notices from both the registry and
-- Filing sources, so the owner notice event id is no longer a foreign key into
-- the registry outbox. The unique event, family and channel key still makes a
-- redelivered notice idempotent, and the optional notice number carries the
-- Filing sequence number rendered into the notice.
ALTER TABLE registry.owner_notice
    DROP CONSTRAINT IF EXISTS owner_notice_event_id_fkey;

ALTER TABLE registry.owner_notice
    ADD COLUMN IF NOT EXISTS notice_number text
    CHECK (notice_number IS NULL OR length(btrim(notice_number)) > 0);

CREATE UNIQUE INDEX IF NOT EXISTS owner_notice_notice_number_key
    ON registry.owner_notice (notice_number)
    WHERE notice_number IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS registry.owner_notice_notice_number_key;
ALTER TABLE registry.owner_notice DROP COLUMN IF EXISTS notice_number;
ALTER TABLE registry.owner_notice
    ADD CONSTRAINT owner_notice_event_id_fkey
    FOREIGN KEY (event_id) REFERENCES registry.domain_events_outbox(event_id);
