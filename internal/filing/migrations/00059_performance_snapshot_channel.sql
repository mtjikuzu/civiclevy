-- +goose Up
-- Channel shares use filed returns as their denominator. Turnaround totals
-- can exceed the observation count, unlike the obligation ratios.
CREATE TABLE filing.performance_snapshot_channel (
    snapshot      bigint NOT NULL REFERENCES filing.performance_snapshot(id),
    tax_type      text   NOT NULL,
    segment       text   NOT NULL,
    office        text   NOT NULL,
    return_type   text   NOT NULL,
    filed         bigint NOT NULL CHECK (filed > 0),
    electronic    bigint NOT NULL CHECK (electronic BETWEEN 0 AND filed),
    by_channel    jsonb  NOT NULL CHECK (jsonb_typeof(by_channel) = 'object'),
    capture_days  bigint NOT NULL CHECK (capture_days >= 0),
    capture_count bigint NOT NULL CHECK (capture_count BETWEEN 0 AND filed - electronic),
    posting_days  bigint NOT NULL CHECK (posting_days >= 0),
    posting_count bigint NOT NULL CHECK (posting_count BETWEEN 0 AND capture_count),
    PRIMARY KEY (snapshot, tax_type, segment, office, return_type)
);
ALTER TABLE filing.performance_snapshot_channel OWNER TO civiclevy_owner;
REVOKE ALL ON filing.performance_snapshot_channel FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.performance_snapshot_channel TO civiclevy_filing_runtime;

CREATE TRIGGER performance_snapshot_channel_append_only_trigger
    BEFORE INSERT OR UPDATE OR DELETE ON filing.performance_snapshot_channel
    FOR EACH ROW EXECUTE FUNCTION filing.performance_snapshot_row_append_only();

-- +goose Down
DROP TABLE filing.performance_snapshot_channel;
