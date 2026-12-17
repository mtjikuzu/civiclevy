-- +goose Up
CREATE TABLE review_delivery (
    event_reference       text        PRIMARY KEY CHECK (length(event_reference) > 0),
    application           text        NOT NULL REFERENCES party_application(reference),
    application_revision  integer     NOT NULL CHECK (application_revision >= 1),
    subject               text        NOT NULL REFERENCES party(reference),
    subject_revision      integer     NOT NULL CHECK (subject_revision >= 1),
    trader_id             text        NOT NULL CHECK (length(trader_id) > 0),
    recipient             text        NOT NULL CHECK (length(recipient) > 0),
    purpose               text        NOT NULL CHECK (length(purpose) > 0),
    review_reasons        text[]      NOT NULL CHECK (cardinality(review_reasons) > 0),
    assessment_time       timestamptz NOT NULL,
    pack_version          text        NOT NULL CHECK (length(pack_version) > 0),
    office                text        NOT NULL CHECK (length(office) > 0),
    state                 text        NOT NULL CHECK (state IN ('pending', 'acknowledged', 'withheld')),
    attempts              integer     NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_retry            timestamptz,
    withholding_reason    text        NOT NULL DEFAULT '',
    withheld_at           timestamptz,
    acknowledged_at       timestamptz,
    receipt_reference     text        NOT NULL DEFAULT '',
    created_at            timestamptz NOT NULL,
    updated_at            timestamptz NOT NULL,
    CONSTRAINT review_delivery_subject_revision_key UNIQUE (subject, subject_revision),
    CONSTRAINT review_delivery_lifecycle_check CHECK (
        (state = 'pending' AND next_retry IS NOT NULL AND acknowledged_at IS NULL
            AND withheld_at IS NULL AND withholding_reason = '' AND receipt_reference = '')
        OR (state = 'withheld' AND attempts >= 1 AND next_retry IS NOT NULL
            AND acknowledged_at IS NULL AND withheld_at IS NOT NULL
            AND length(withholding_reason) > 0 AND receipt_reference = '')
        OR (state = 'acknowledged' AND attempts >= 1 AND next_retry IS NULL
            AND acknowledged_at IS NOT NULL AND withheld_at IS NULL
            AND withholding_reason = '' AND length(receipt_reference) > 0)
    )
);

CREATE INDEX review_delivery_due_idx
    ON review_delivery (next_retry, event_reference)
    WHERE state IN ('pending', 'withheld');

CREATE TABLE review_delivery_attempt (
    id                 bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_reference    text        NOT NULL REFERENCES review_delivery(event_reference),
    attempt_number     integer     NOT NULL CHECK (attempt_number >= 1),
    outcome            text        NOT NULL CHECK (outcome IN ('acknowledged', 'failed', 'withheld')),
    reason             text        NOT NULL DEFAULT '',
    basis_reference    text        NOT NULL DEFAULT '',
    receipt_reference  text        NOT NULL DEFAULT '',
    attempted_at       timestamptz NOT NULL,
    next_retry         timestamptz,
    CONSTRAINT review_delivery_attempt_number_key UNIQUE (event_reference, attempt_number),
    CONSTRAINT review_delivery_attempt_result_check CHECK (
        (outcome = 'acknowledged' AND next_retry IS NULL AND length(receipt_reference) > 0)
        OR (outcome IN ('failed', 'withheld') AND next_retry IS NOT NULL AND receipt_reference = '')
    )
);

CREATE INDEX review_delivery_attempt_event_idx
    ON review_delivery_attempt (event_reference, attempt_number);

CREATE TABLE review_delivery_receipt (
    event_reference    text        PRIMARY KEY REFERENCES review_delivery(event_reference),
    receipt_reference  text        NOT NULL CHECK (length(receipt_reference) > 0),
    acknowledged_at    timestamptz NOT NULL
);

CREATE TABLE joint_risk_receiver_event (
    event_reference    text        PRIMARY KEY CHECK (length(event_reference) > 0),
    recipient          text        NOT NULL CHECK (length(recipient) > 0),
    trader_id          text        NOT NULL CHECK (length(trader_id) > 0),
    review_reasons     text[]      NOT NULL CHECK (cardinality(review_reasons) > 0),
    assessment_time    timestamptz NOT NULL,
    revision           integer     NOT NULL CHECK (revision >= 1),
    receipt_reference  text        NOT NULL CHECK (length(receipt_reference) > 0),
    received_at        timestamptz NOT NULL
);

CREATE INDEX joint_risk_receiver_trader_idx
    ON joint_risk_receiver_event (trader_id, revision);

-- +goose Down
DROP INDEX joint_risk_receiver_trader_idx;
DROP TABLE joint_risk_receiver_event;
DROP TABLE review_delivery_receipt;
DROP INDEX review_delivery_attempt_event_idx;
DROP TABLE review_delivery_attempt;
DROP INDEX review_delivery_due_idx;
DROP TABLE review_delivery;
