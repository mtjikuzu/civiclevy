-- +goose Up
-- Filing's inbound event ledger. Each consumed registry event is recorded once
-- per source and event id in the transaction that applies it, so redelivery is
-- a no-op and a failed apply leaves nothing behind.
CREATE TABLE filing.inbox_event (
    source text NOT NULL,
    event_id text NOT NULL,
    type text NOT NULL,
    subject text NOT NULL,
    applied_at timestamptz NOT NULL,
    PRIMARY KEY (source, event_id)
);
ALTER TABLE filing.inbox_event OWNER TO civiclevy_owner;

REVOKE ALL ON filing.inbox_event FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.inbox_event TO civiclevy_filing_runtime;

-- +goose Down
-- Inbound events are retained as the record of what Filing consumed, so
-- rollback is a forward migration.
SELECT 1;
