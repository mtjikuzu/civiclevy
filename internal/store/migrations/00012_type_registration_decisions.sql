-- +goose Up
ALTER TABLE registration_decision DROP CONSTRAINT IF EXISTS registration_decision_target_fkey;
ALTER TABLE registration_decision DROP CONSTRAINT IF EXISTS registration_decision_action_check;
ALTER TABLE registration_decision
    ADD CONSTRAINT registration_decision_action_check
    CHECK (action IN ('submitted', 'held', 'returned', 'rejected', 'approved', 'withdrawn', 'revised', 'activated', 'activation_blocked'));

CREATE TABLE type_registration_decision (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    target          text        NOT NULL REFERENCES type_registration(reference),
    target_revision integer     NOT NULL CHECK (target_revision >= 1),
    action          text        NOT NULL CHECK (action IN ('approved', 'rejected', 'withdrawn', 'activation_blocked')),
    actor           text        NOT NULL CHECK (length(actor) > 0),
    office          text        NOT NULL CHECK (length(office) > 0),
    reason          text        NOT NULL DEFAULT '',
    recorded_at     timestamptz NOT NULL,
    pack_version    text        NOT NULL CHECK (length(pack_version) > 0)
);

CREATE INDEX type_registration_decision_target_idx
    ON type_registration_decision (target, id);

-- +goose StatementBegin
CREATE FUNCTION reject_type_registration_decision_mutation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'type_registration_decision is append-only';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER type_registration_decision_no_mutation
    BEFORE UPDATE OR DELETE ON type_registration_decision
    FOR EACH ROW
    EXECUTE FUNCTION reject_type_registration_decision_mutation();

CREATE INDEX type_registration_due_idx
    ON type_registration (effective_start, requested_at, reference)
    WHERE state = 'approved';

CREATE TABLE type_registration_activation_block (
    registration text        NOT NULL REFERENCES type_registration(reference),
    day          date        NOT NULL,
    reason       text        NOT NULL CHECK (length(reason) > 0),
    recorded_at  timestamptz NOT NULL,
    PRIMARY KEY (registration, day)
);

-- +goose Down
DROP TABLE type_registration_activation_block;
DROP INDEX type_registration_due_idx;
DROP TRIGGER IF EXISTS type_registration_decision_no_mutation ON type_registration_decision;
DROP FUNCTION IF EXISTS reject_type_registration_decision_mutation();
DROP INDEX type_registration_decision_target_idx;
DROP TABLE type_registration_decision;
ALTER TABLE registration_decision DROP CONSTRAINT IF EXISTS registration_decision_action_check;
ALTER TABLE registration_decision
    ADD CONSTRAINT registration_decision_action_check
    CHECK (action IN ('submitted', 'held', 'returned', 'rejected', 'approved', 'withdrawn', 'revised'));
ALTER TABLE registration_decision
    ADD CONSTRAINT registration_decision_target_fkey
    FOREIGN KEY (target) REFERENCES party_application(reference);
