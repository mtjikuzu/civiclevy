-- +goose Up
-- Claim before saving the draft so concurrent deliveries serialize on the packet.
CREATE TABLE field_packet (
    packet_id text PRIMARY KEY,
    digest bytea NOT NULL,
    application text NOT NULL UNIQUE REFERENCES party_application(reference) DEFERRABLE INITIALLY DEFERRED
);

-- +goose Down
DROP TABLE field_packet;
