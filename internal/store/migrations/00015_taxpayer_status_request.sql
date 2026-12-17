-- +goose Up
ALTER TABLE taxpayer DROP CONSTRAINT IF EXISTS taxpayer_status_check;
ALTER TABLE taxpayer
    ADD CONSTRAINT taxpayer_status_check
    CHECK (status IN ('active', 'dormant', 'suspended'));
ALTER TABLE taxpayer ADD COLUMN IF NOT EXISTS revision integer NOT NULL DEFAULT 1 CHECK (revision >= 1);

CREATE TABLE taxpayer_status_request (
    reference            text        PRIMARY KEY,
    taxpayer             text        NOT NULL REFERENCES taxpayer(reference),
    target_revision      integer     NOT NULL CHECK (target_revision >= 1),
    previous_state       text        NOT NULL CHECK (previous_state IN ('active', 'dormant', 'suspended')),
    proposed_state       text        NOT NULL CHECK (proposed_state IN ('suspended', 'active')),
    reason               text        NOT NULL CHECK (length(reason) > 0),
    supporting_reference text        NOT NULL DEFAULT '',
    event_date           date,
    maker                text        NOT NULL CHECK (length(maker) > 0),
    decision_state       text        NOT NULL CHECK (decision_state IN ('pending', 'approved', 'rejected')),
    decided_by           text        NOT NULL DEFAULT '',
    decided_at           timestamptz,
    decision_reason      text        NOT NULL DEFAULT '',
    effective_date       date,
    created_at           timestamptz NOT NULL,
    updated_at           timestamptz NOT NULL
);

CREATE UNIQUE INDEX taxpayer_status_request_one_pending
    ON taxpayer_status_request (taxpayer)
    WHERE decision_state = 'pending';

CREATE INDEX taxpayer_status_request_taxpayer_idx
    ON taxpayer_status_request (taxpayer, created_at, reference);

CREATE TABLE taxpayer_status_decision (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    target          text        NOT NULL REFERENCES taxpayer(reference),
    target_revision integer     NOT NULL CHECK (target_revision >= 1),
    action          text        NOT NULL CHECK (action IN ('status_proposed', 'status_rejected', 'suspended', 'reactivated')),
    actor           text        NOT NULL CHECK (length(actor) > 0),
    office          text        NOT NULL CHECK (length(office) > 0),
    reason          text        NOT NULL DEFAULT '',
    recorded_at     timestamptz NOT NULL,
    pack_version    text        NOT NULL CHECK (length(pack_version) > 0)
);

CREATE INDEX taxpayer_status_decision_target_idx
    ON taxpayer_status_decision (target, id);

-- +goose StatementBegin
CREATE FUNCTION reject_taxpayer_status_decision_mutation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'taxpayer_status_decision is append-only';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER taxpayer_status_decision_no_mutation
    BEFORE UPDATE OR DELETE ON taxpayer_status_decision
    FOR EACH ROW
    EXECUTE FUNCTION reject_taxpayer_status_decision_mutation();

-- +goose Down
DROP TRIGGER IF EXISTS taxpayer_status_decision_no_mutation ON taxpayer_status_decision;
DROP FUNCTION IF EXISTS reject_taxpayer_status_decision_mutation();
DROP INDEX IF EXISTS taxpayer_status_decision_target_idx;
DROP TABLE taxpayer_status_decision;
DROP INDEX IF EXISTS taxpayer_status_request_taxpayer_idx;
DROP INDEX IF EXISTS taxpayer_status_request_one_pending;
DROP TABLE taxpayer_status_request;
ALTER TABLE taxpayer DROP COLUMN IF EXISTS revision;
ALTER TABLE taxpayer DROP CONSTRAINT IF EXISTS taxpayer_status_check;
ALTER TABLE taxpayer
    ADD CONSTRAINT taxpayer_status_check CHECK (status IN ('active'));
