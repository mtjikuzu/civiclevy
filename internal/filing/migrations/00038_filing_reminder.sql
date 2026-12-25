-- +goose Up
-- One row per obligation and reminder offset. sent_on records the statutory
-- local day the reminder was sent; a null sent_on records an offset that
-- passed while the system was down and was skipped so later offsets do not
-- arrive as a flood.
CREATE TABLE filing.obligation_reminder (
    obligation  text    NOT NULL REFERENCES filing.obligation(reference),
    offset_days integer NOT NULL,
    sent_on     text    CHECK (sent_on IS NULL OR length(sent_on) > 0),
    CONSTRAINT obligation_reminder_obligation_offset_key
        UNIQUE (obligation, offset_days)
);
ALTER TABLE filing.obligation_reminder OWNER TO civiclevy_owner;

CREATE INDEX obligation_reminder_obligation_idx
    ON filing.obligation_reminder (obligation, offset_days);

REVOKE ALL ON filing.obligation_reminder FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.obligation_reminder TO civiclevy_filing_runtime;

-- +goose Down
DROP INDEX filing.obligation_reminder_obligation_idx;
DROP TABLE filing.obligation_reminder;
