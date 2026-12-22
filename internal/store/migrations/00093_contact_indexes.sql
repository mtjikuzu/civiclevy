-- +goose Up
CREATE INDEX party_email_idx ON party_profile_version ((profile #>> '{channels,email}'));
CREATE INDEX party_phone_idx ON party_profile_version ((profile #>> '{channels,phone}'));
CREATE INDEX application_email_idx ON party_application_version ((profile #>> '{channels,email}'));
CREATE INDEX application_phone_idx ON party_application_version ((profile #>> '{channels,phone}'));

-- +goose Down
DROP INDEX application_phone_idx, application_email_idx, party_phone_idx, party_email_idx;
