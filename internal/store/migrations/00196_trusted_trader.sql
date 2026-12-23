-- +goose Up
-- Pin the evaluated component to the immutable source revision and pack.
ALTER TABLE customs_party_change ADD COLUMN trusted_weight integer,
    ADD CONSTRAINT trusted_tier_decision CHECK (
        (trusted_weight IS NOT NULL) = (payload ? 'aeo_tier'));
CREATE INDEX customs_latest_tier ON customs_party_change (taxpayer, version DESC)
    WHERE trusted_weight IS NOT NULL;

-- +goose Down
DROP INDEX customs_latest_tier;
ALTER TABLE customs_party_change DROP COLUMN trusted_weight;
