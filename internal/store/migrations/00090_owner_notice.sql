-- +goose Up
CREATE TABLE owner_notice (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id text NOT NULL REFERENCES domain_events_outbox(event_id),
    family text NOT NULL,
    channel text,
    recipient text,
    language text NOT NULL,
    pack_version text NOT NULL,
    template_version integer CHECK (template_version > 0),
    body text,
    state text NOT NULL,
    reason text,
    UNIQUE NULLS NOT DISTINCT (event_id, family, channel),
    CHECK (
        (state = 'pending' AND channel IS NOT NULL AND recipient IS NOT NULL
         AND template_version IS NOT NULL AND body IS NOT NULL AND reason IS NULL)
        OR
        (state = 'unsendable' AND channel IS NULL AND recipient IS NULL
         AND template_version IS NULL AND body IS NULL AND reason IS NOT NULL)
    )
);

-- +goose Down
DROP TABLE owner_notice;
