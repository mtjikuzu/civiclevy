-- +goose Up
-- Representative roles gain a lifecycle. A role starts verified, may be
-- suspended and reinstated, and is withdrawn for good. Each change is a
-- maker-checker request with a reason, and a practice number is unique among
-- the roles of one kind that are still active (verified or suspended).
ALTER TABLE representative_agent DROP CONSTRAINT representative_agent_state_check;
ALTER TABLE representative_agent ADD CONSTRAINT representative_agent_state_check
    CHECK (state IN ('verified', 'suspended', 'withdrawn'));

-- A withdrawn role frees the taxpayer to register the same kind again.
DROP INDEX representative_agent_taxpayer_kind;
CREATE UNIQUE INDEX representative_agent_taxpayer_kind
    ON representative_agent (taxpayer, kind)
    WHERE state IN ('verified', 'suspended');

CREATE UNIQUE INDEX representative_agent_practice_active
    ON representative_agent (kind, practice_number)
    WHERE practice_number <> '' AND state IN ('verified', 'suspended');

CREATE TABLE representative_role_request (
    reference       text        PRIMARY KEY CHECK (length(reference) > 0),
    agent           text        NOT NULL REFERENCES representative_agent(reference),
    previous_state  text        NOT NULL CHECK (previous_state IN ('verified', 'suspended')),
    proposed_state  text        NOT NULL CHECK (proposed_state IN ('verified', 'suspended', 'withdrawn')),
    reason          text        NOT NULL CHECK (length(btrim(reason)) > 0),
    proposed_by     text        NOT NULL CHECK (length(proposed_by) > 0),
    proposed_at     timestamptz NOT NULL,
    decision_state  text        NOT NULL CHECK (decision_state IN ('pending', 'approved', 'rejected')),
    decided_by      text        NOT NULL DEFAULT '',
    decided_at      timestamptz,
    decision_reason text        NOT NULL DEFAULT '',
    ended_mandates  integer     NOT NULL DEFAULT 0 CHECK (ended_mandates >= 0),
    revision        integer     NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at      timestamptz NOT NULL,
    updated_at      timestamptz NOT NULL,
    CONSTRAINT representative_role_request_changes_state CHECK (previous_state <> proposed_state)
);

CREATE UNIQUE INDEX representative_role_request_one_pending
    ON representative_role_request (agent)
    WHERE decision_state = 'pending';

CREATE INDEX representative_role_request_agent_idx
    ON representative_role_request (agent, created_at, reference);

-- +goose Down
DROP INDEX IF EXISTS representative_role_request_agent_idx;
DROP INDEX IF EXISTS representative_role_request_one_pending;
DROP TABLE representative_role_request;
DROP INDEX IF EXISTS representative_agent_practice_active;
DELETE FROM representative_mandate WHERE representative_agent IN (SELECT reference FROM representative_agent WHERE state <> 'verified');
DELETE FROM representative_agent WHERE state <> 'verified';
ALTER TABLE representative_agent DROP CONSTRAINT representative_agent_state_check;
ALTER TABLE representative_agent ADD CONSTRAINT representative_agent_state_check CHECK (state IN ('verified'));
DROP INDEX IF EXISTS representative_agent_taxpayer_kind;
CREATE UNIQUE INDEX representative_agent_taxpayer_kind ON representative_agent (taxpayer, kind);
