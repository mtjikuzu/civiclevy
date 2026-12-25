-- +goose Up
-- Every return version records one of the five filing channels.
ALTER TABLE filing.return_version
    ADD CONSTRAINT return_version_channel_allowed
    CHECK (channel IN ('api', 'portal', 'upload', 'bulk', 'counter'));

-- +goose Down
ALTER TABLE filing.return_version
    DROP CONSTRAINT return_version_channel_allowed;
