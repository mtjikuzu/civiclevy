-- +goose Up
ALTER TABLE type_registration_decision DROP CONSTRAINT IF EXISTS type_registration_decision_action_check;
ALTER TABLE type_registration_decision
    ADD CONSTRAINT type_registration_decision_action_check
    CHECK (action IN ('approved', 'rejected', 'withdrawn', 'activation_blocked',
                      'status_proposed', 'status_rejected', 'suspended', 'reactivated', 'closed'));

ALTER TABLE registration_decision DROP CONSTRAINT IF EXISTS registration_decision_action_check;
ALTER TABLE registration_decision
    ADD CONSTRAINT registration_decision_action_check
    CHECK (action IN ('submitted', 'held', 'returned', 'rejected', 'approved', 'withdrawn',
                      'revised', 'activated', 'activation_blocked', 'status_proposed',
                      'status_rejected', 'suspended', 'reactivated', 'closed'));

CREATE TABLE type_registration_status_request (
    reference            text        PRIMARY KEY,
    registration         text        NOT NULL REFERENCES type_registration(reference),
    target_revision      integer     NOT NULL CHECK (target_revision >= 1),
    previous_state       text        NOT NULL CHECK (previous_state IN ('pending', 'approved', 'rejected', 'active', 'suspended', 'closed', 'cancelled')),
    proposed_state       text        NOT NULL CHECK (proposed_state IN ('suspended', 'active', 'closed', 'cancelled')),
    reason               text        NOT NULL CHECK (length(reason) > 0),
    supporting_reference text        NOT NULL DEFAULT '',
    event_date           date,
    maker                text        NOT NULL CHECK (length(maker) > 0),
    decision_state       text        NOT NULL CHECK (decision_state IN ('pending', 'approved', 'rejected')),
    decided_by           text        NOT NULL DEFAULT '',
    decided_at           timestamptz,
    decision_reason      text        NOT NULL DEFAULT '',
    created_at           timestamptz NOT NULL,
    updated_at           timestamptz NOT NULL
);

CREATE UNIQUE INDEX type_registration_status_one_pending
    ON type_registration_status_request (registration)
    WHERE decision_state = 'pending';

CREATE INDEX type_registration_status_registration_idx
    ON type_registration_status_request (registration, created_at, reference);

-- +goose Down
DROP INDEX type_registration_status_registration_idx;
DROP INDEX type_registration_status_one_pending;
DROP TABLE type_registration_status_request;
ALTER TABLE registration_decision DROP CONSTRAINT IF EXISTS registration_decision_action_check;
ALTER TABLE registration_decision
    ADD CONSTRAINT registration_decision_action_check
    CHECK (action IN ('submitted', 'held', 'returned', 'rejected', 'approved', 'withdrawn', 'revised', 'activated', 'activation_blocked'));
ALTER TABLE type_registration_decision DROP CONSTRAINT IF EXISTS type_registration_decision_action_check;
ALTER TABLE type_registration_decision
    ADD CONSTRAINT type_registration_decision_action_check
    CHECK (action IN ('approved', 'rejected', 'withdrawn', 'activation_blocked'));
