-- +goose Up
CREATE TABLE clearance_case (
    reference   text        PRIMARY KEY CHECK (length(reference) > 0),
    retry_key   text        NOT NULL CHECK (length(retry_key) > 0),
    state       text        NOT NULL CHECK (state IN ('open', 'closed')),
    revision    integer     NOT NULL CHECK (revision >= 1),
    created_at  timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL
);

CREATE INDEX clearance_case_retry_key_idx ON clearance_case (retry_key);

CREATE TABLE task_notice (
    id                    bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    case_ref              text        NOT NULL REFERENCES clearance_case(reference),
    destination           text        NOT NULL CHECK (length(destination) > 0),
    action                text        NOT NULL CHECK (length(action) > 0),
    idempotency_key       text        NOT NULL CHECK (length(idempotency_key) > 0),
    deadline              timestamptz NOT NULL,
    acknowledgement_state text        NOT NULL CHECK (acknowledgement_state ~ '^(pending|acknowledged)$'),
    acknowledged_at       timestamptz,
    escalation_state      text        NOT NULL CHECK (escalation_state ~ '^(pending|escalated)$'),
    escalated_at          timestamptz,
    escalation_event_id   text        NOT NULL DEFAULT '',
    created_at            timestamptz NOT NULL,
    updated_at            timestamptz NOT NULL,
    CONSTRAINT task_notice_idempotency_key_key UNIQUE (idempotency_key),
    CONSTRAINT task_notice_acknowledgement_check CHECK (
        (acknowledgement_state ~ '^pending$' AND acknowledged_at IS NULL)
        OR (acknowledgement_state = 'acknowledged' AND acknowledged_at IS NOT NULL)
    ),
    CONSTRAINT task_notice_escalation_check CHECK (
        (escalation_state ~ '^pending$' AND escalated_at IS NULL AND length(escalation_event_id) = 0)
        OR (escalation_state = 'escalated' AND escalated_at IS NOT NULL AND length(escalation_event_id) > 0)
    )
);

CREATE INDEX task_notice_case_idx ON task_notice (case_ref, id);
CREATE INDEX task_notice_due_idx ON task_notice (deadline, id)
    WHERE acknowledgement_state LIKE 'pending' AND escalation_state LIKE 'pending';

-- +goose Down
DROP INDEX task_notice_due_idx;
DROP INDEX task_notice_case_idx;
DROP TABLE task_notice;
DROP INDEX clearance_case_retry_key_idx;
DROP TABLE clearance_case;
