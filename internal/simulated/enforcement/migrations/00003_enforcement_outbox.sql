-- +goose Up
-- Enforcement publishes its relief hold events through its own
-- transactional outbox and the shared dispatcher's durable delivery tables.
CREATE TABLE enforcement.outbox (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id     text        NOT NULL UNIQUE,
    specversion  text        NOT NULL CHECK (specversion = '1.0'),
    event_type   text        NOT NULL,
    source       text        NOT NULL,
    subject      text        NOT NULL,
    revision     integer     NOT NULL,
    sequence     integer     NOT NULL CHECK (sequence > 0),
    event_time   timestamptz NOT NULL,
    data         jsonb       NOT NULL,
    envelope     jsonb       NOT NULL,
    published_at timestamptz,
    CONSTRAINT outbox_subject_sequence_key UNIQUE (subject, revision, sequence)
);

CREATE INDEX outbox_subject_order_idx
    ON enforcement.outbox (subject, revision, sequence);

CREATE SEQUENCE enforcement.outbox_sequence_seq;

CREATE TABLE enforcement.event_delivery (
    id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    destination      text        NOT NULL CHECK (length(destination) > 0),
    event_id         text        NOT NULL REFERENCES enforcement.outbox(event_id),
    subject          text        NOT NULL CHECK (length(subject) > 0),
    revision         integer     NOT NULL CHECK (revision >= 0),
    sequence         integer     NOT NULL CHECK (sequence > 0),
    outbox_id        bigint      NOT NULL,
    state            text        NOT NULL CHECK (state ~ '^(pending|claimed|acknowledged|dead_lettered)$'),
    attempts         integer     NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at  timestamptz,
    lease_owner      text        NOT NULL DEFAULT '',
    lease_token      text        NOT NULL DEFAULT '',
    lease_expires_at timestamptz,
    last_error       text        NOT NULL DEFAULT '',
    acknowledged_at  timestamptz,
    dead_lettered_at timestamptz,
    created_at       timestamptz NOT NULL,
    updated_at       timestamptz NOT NULL,
    CONSTRAINT event_delivery_destination_event_key UNIQUE (destination, event_id),
    CONSTRAINT event_delivery_lifecycle_check CHECK (
        (state = 'pending' AND next_attempt_at IS NOT NULL AND acknowledged_at IS NULL
            AND dead_lettered_at IS NULL AND lease_owner = '' AND lease_token = ''
            AND lease_expires_at IS NULL)
        OR (state = 'claimed' AND next_attempt_at IS NULL AND acknowledged_at IS NULL
            AND dead_lettered_at IS NULL AND length(lease_owner) > 0
            AND length(lease_token) > 0 AND lease_expires_at IS NOT NULL AND attempts >= 1)
        OR (state = 'acknowledged' AND next_attempt_at IS NULL AND acknowledged_at IS NOT NULL
            AND dead_lettered_at IS NULL AND lease_owner = '' AND lease_token = ''
            AND lease_expires_at IS NULL AND attempts >= 1)
        OR (state = 'dead_lettered' AND next_attempt_at IS NULL AND acknowledged_at IS NULL
            AND dead_lettered_at IS NOT NULL AND lease_owner = '' AND lease_token = ''
            AND lease_expires_at IS NULL AND attempts >= 1)
    )
);

CREATE INDEX event_delivery_order_idx
    ON enforcement.event_delivery (destination, subject, revision, sequence, outbox_id);

CREATE INDEX event_delivery_due_idx
    ON enforcement.event_delivery (destination, next_attempt_at)
    WHERE state = 'pending';

CREATE INDEX event_delivery_lease_idx
    ON enforcement.event_delivery (lease_expires_at)
    WHERE state = 'claimed';

CREATE TABLE enforcement.event_delivery_attempt (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    delivery_id     bigint      NOT NULL REFERENCES enforcement.event_delivery(id),
    destination     text        NOT NULL,
    event_id        text        NOT NULL,
    attempt_number  integer     NOT NULL CHECK (attempt_number >= 1),
    outcome         text        NOT NULL CHECK (outcome ~ '^(acknowledged|failed|abandoned)$'),
    error           text        NOT NULL DEFAULT '',
    attempted_at    timestamptz NOT NULL,
    next_attempt_at timestamptz,
    CONSTRAINT event_delivery_attempt_number_key UNIQUE (delivery_id, attempt_number),
    CONSTRAINT event_delivery_attempt_result_check CHECK (
        (outcome = 'acknowledged' AND next_attempt_at IS NULL)
        OR outcome IN ('failed', 'abandoned')
    )
);

CREATE INDEX event_delivery_attempt_order_idx
    ON enforcement.event_delivery_attempt (delivery_id, attempt_number);

CREATE TABLE enforcement.event_dead_letter (
    id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    delivery_id      bigint      NOT NULL REFERENCES enforcement.event_delivery(id),
    destination      text        NOT NULL,
    event_id         text        NOT NULL,
    subject          text        NOT NULL,
    revision         integer     NOT NULL,
    sequence         integer     NOT NULL,
    attempts         integer     NOT NULL CHECK (attempts >= 1),
    last_error       text        NOT NULL DEFAULT '',
    dead_lettered_at timestamptz NOT NULL,
    recovered_at     timestamptz,
    recovery_action  text        NOT NULL DEFAULT '',
    CONSTRAINT event_dead_letter_recovery_check CHECK (
        (recovered_at IS NULL AND recovery_action = '')
        OR (recovered_at IS NOT NULL AND length(recovery_action) > 0)
    )
);

CREATE UNIQUE INDEX event_dead_letter_unresolved_idx
    ON enforcement.event_dead_letter (delivery_id)
    WHERE recovered_at IS NULL;

CREATE INDEX event_dead_letter_list_idx
    ON enforcement.event_dead_letter (destination, dead_lettered_at, id);

ALTER TABLE enforcement.outbox OWNER TO civiclevy_owner;
ALTER TABLE enforcement.event_delivery OWNER TO civiclevy_owner;
ALTER TABLE enforcement.event_delivery_attempt OWNER TO civiclevy_owner;
ALTER TABLE enforcement.event_dead_letter OWNER TO civiclevy_owner;
ALTER SEQUENCE enforcement.outbox_id_seq OWNER TO civiclevy_owner;
ALTER SEQUENCE enforcement.outbox_sequence_seq OWNER TO civiclevy_owner;
ALTER SEQUENCE enforcement.event_delivery_id_seq OWNER TO civiclevy_owner;
ALTER SEQUENCE enforcement.event_delivery_attempt_id_seq OWNER TO civiclevy_owner;
ALTER SEQUENCE enforcement.event_dead_letter_id_seq OWNER TO civiclevy_owner;

REVOKE ALL ON
    enforcement.outbox,
    enforcement.event_delivery,
    enforcement.event_delivery_attempt,
    enforcement.event_dead_letter
FROM PUBLIC, civiclevy_runtime, civiclevy_enforcement_runtime;
REVOKE ALL ON SEQUENCE
    enforcement.outbox_id_seq,
    enforcement.outbox_sequence_seq,
    enforcement.event_delivery_id_seq,
    enforcement.event_delivery_attempt_id_seq,
    enforcement.event_dead_letter_id_seq
FROM PUBLIC, civiclevy_runtime, civiclevy_enforcement_runtime;

GRANT SELECT, INSERT, UPDATE, DELETE ON
    enforcement.outbox,
    enforcement.event_delivery,
    enforcement.event_delivery_attempt,
    enforcement.event_dead_letter
TO civiclevy_enforcement_runtime;
GRANT USAGE ON SEQUENCE
    enforcement.outbox_id_seq,
    enforcement.outbox_sequence_seq,
    enforcement.event_delivery_id_seq,
    enforcement.event_delivery_attempt_id_seq,
    enforcement.event_dead_letter_id_seq
TO civiclevy_enforcement_runtime;

-- +goose Down
DROP TABLE enforcement.event_dead_letter;
DROP TABLE enforcement.event_delivery_attempt;
DROP TABLE enforcement.event_delivery;
DROP SEQUENCE enforcement.outbox_sequence_seq;
DROP TABLE enforcement.outbox;
