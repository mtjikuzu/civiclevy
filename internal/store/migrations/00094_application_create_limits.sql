-- +goose Up
CREATE INDEX party_application_owner_creates
    ON party_application (owner, created_at DESC)
    WHERE source = 'self_service' AND purpose = 'full';

-- +goose Down
DROP INDEX party_application_owner_creates;
