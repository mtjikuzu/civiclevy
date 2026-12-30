-- +goose Up
-- One signed callback received from a configured payment provider. The whole
-- callback body and its signature are kept; (provider, provider_reference) is
-- the identity and content_sha256 detects a replayed reference with new content.
CREATE TABLE payments.provider_event (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    provider text NOT NULL CHECK (length(btrim(provider)) > 0),
    provider_reference text NOT NULL CHECK (length(btrim(provider_reference)) > 0),
    amount_minor bigint NOT NULL CHECK (amount_minor > 0),
    content_sha256 text NOT NULL CHECK (content_sha256 ~ '^[0-9a-f]{64}$'),
    body jsonb NOT NULL CHECK (jsonb_typeof(body) = 'object'),
    signature text NOT NULL CHECK (length(btrim(signature)) > 0),
    signed_at timestamptz NOT NULL,
    received_at timestamptz NOT NULL,
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    CONSTRAINT provider_event_identity UNIQUE (provider, provider_reference)
);

CREATE INDEX provider_event_provider_received
    ON payments.provider_event (provider, received_at DESC);

ALTER TABLE payments.provider_event OWNER TO civiclevy_owner;
REVOKE ALL ON payments.provider_event FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.provider_event TO civiclevy_payments_runtime;
GRANT USAGE, SELECT ON SEQUENCE payments.provider_event_id_seq TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.provider_event;
