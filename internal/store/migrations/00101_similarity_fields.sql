-- +goose Up
ALTER TABLE identity_record
    ADD COLUMN gender text NOT NULL DEFAULT '',
    ADD COLUMN trade_number text NOT NULL DEFAULT '',
    ADD COLUMN trading_names text[];

UPDATE identity_record i
SET trading_names = ARRAY(SELECT jsonb_array_elements_text(v.profile->'trading_names'))
FROM party_application_version v
WHERE i.application = v.application AND i.revision = v.revision
    AND jsonb_typeof(v.profile->'trading_names') = 'array';

-- +goose Down
ALTER TABLE identity_record DROP COLUMN trading_names, DROP COLUMN trade_number, DROP COLUMN gender;
