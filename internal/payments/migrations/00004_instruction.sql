-- +goose Up
CREATE TABLE payments.instruction (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    source         text        NOT NULL CHECK (length(btrim(source)) > 0),
    message        text        NOT NULL CHECK (length(btrim(message)) > 0),
    reference      text        NOT NULL CHECK (length(btrim(reference)) > 0),
    content_sha256 text        NOT NULL CHECK (content_sha256 ~ '^[0-9a-f]{64}$'),
    state          text        NOT NULL CHECK (state IN ('sent', 'answered', 'refused')),
    sent_at        timestamptz NOT NULL,
    answered_at    timestamptz,
    refused_at     timestamptz,
    reason         text        CHECK (reason IS NULL OR length(btrim(reason)) > 0),
    alerted_at     timestamptz,
    alert_run_id   bigint REFERENCES payments.job_run(id),
    parked         jsonb       CHECK (parked IS NULL OR jsonb_typeof(parked) = 'object'),
    revision       integer     NOT NULL DEFAULT 1 CHECK (revision > 0),
    UNIQUE (source, message, reference),
    CHECK (
        (state = 'sent' AND answered_at IS NULL AND refused_at IS NULL AND reason IS NULL)
        OR (state = 'answered' AND answered_at IS NOT NULL AND refused_at IS NULL AND reason IS NULL)
        OR (state = 'refused' AND refused_at IS NOT NULL AND reason IS NOT NULL AND answered_at IS NULL)
    ),
    CHECK ((alerted_at IS NULL) = (alert_run_id IS NULL))
);

CREATE INDEX instruction_by_state ON payments.instruction (state, id DESC);
CREATE INDEX instruction_pending_alert ON payments.instruction (sent_at)
    WHERE state = 'sent' AND alerted_at IS NULL;

ALTER TABLE payments.instruction OWNER TO civiclevy_owner;
REVOKE ALL ON payments.instruction FROM PUBLIC, civiclevy_payments_runtime;
GRANT SELECT, INSERT, UPDATE ON payments.instruction TO civiclevy_payments_runtime;
GRANT USAGE ON SEQUENCE payments.instruction_id_seq TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.instruction;
