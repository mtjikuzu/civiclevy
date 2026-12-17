-- +goose Up
ALTER TABLE taxpayer_status_decision DROP CONSTRAINT IF EXISTS taxpayer_status_decision_action_check;
ALTER TABLE taxpayer_status_decision
    ADD CONSTRAINT taxpayer_status_decision_action_check
    CHECK (action IN ('status_proposed', 'status_rejected', 'suspended', 'reactivated', 'dormant'));

CREATE TABLE taxpayer_activity (
    id                    bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    taxpayer              text        NOT NULL,
    kind                  text        NOT NULL CHECK (kind IN (
                              'registration', 'profile_change', 'type_activation',
                              'type_reactivation', 'taxpayer_reactivation', 'vat_filing')),
    activity_date         date        NOT NULL,
    source                text        NOT NULL DEFAULT '',
    actor                 text        NOT NULL DEFAULT '',
    office                text        NOT NULL DEFAULT '',
    recorded_at           timestamptz NOT NULL,
    correlation_reference text        NOT NULL DEFAULT ''
);

CREATE INDEX taxpayer_activity_taxpayer_idx
    ON taxpayer_activity (taxpayer, activity_date DESC, id DESC);

-- +goose StatementBegin
CREATE FUNCTION reject_taxpayer_activity_mutation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'taxpayer_activity is append-only';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER taxpayer_activity_no_mutation
    BEFORE UPDATE OR DELETE ON taxpayer_activity
    FOR EACH ROW
    EXECUTE FUNCTION reject_taxpayer_activity_mutation();

CREATE TABLE taxpayer_dormancy_exception (
    taxpayer    text        NOT NULL,
    day         date        NOT NULL,
    reason      text        NOT NULL CHECK (length(reason) > 0),
    recorded_at timestamptz NOT NULL,
    PRIMARY KEY (taxpayer, day)
);

CREATE TABLE daily_run_state (
    id                   smallint    PRIMARY KEY CHECK (id = 1),
    last_run_day         date,
    last_run_at          timestamptz,
    last_activated_count integer     NOT NULL DEFAULT 0,
    last_dormant_count   integer     NOT NULL DEFAULT 0
);

INSERT INTO daily_run_state (id) VALUES (1);

-- Backfill qualifying activity for records created before activity tracking.
INSERT INTO taxpayer_activity
    (taxpayer, kind, activity_date, source, actor, office, recorded_at, correlation_reference)
SELECT t.reference, 'registration', t.registered_on, t.reference, '', '', t.created_at, ''
FROM taxpayer t;

INSERT INTO taxpayer_activity
    (taxpayer, kind, activity_date, source, actor, office, recorded_at, correlation_reference)
SELECT r.taxpayer, 'type_activation',
       COALESCE(r.effective_start, (h.recorded_at AT TIME ZONE 'UTC')::date),
       r.reference, h.actor, h.office, h.recorded_at, h.correlation_reference
FROM history_record h
JOIN type_registration r ON r.reference = h.target
WHERE h.action = 'type_registration_activated';

INSERT INTO taxpayer_activity
    (taxpayer, kind, activity_date, source, actor, office, recorded_at, correlation_reference)
SELECT r.taxpayer, 'type_reactivation', (h.recorded_at AT TIME ZONE 'UTC')::date,
       r.reference, h.actor, h.office, h.recorded_at, h.correlation_reference
FROM history_record h
JOIN type_registration r ON r.reference = h.target
WHERE h.action = 'type_registration_reactivated';

INSERT INTO taxpayer_activity
    (taxpayer, kind, activity_date, source, actor, office, recorded_at, correlation_reference)
SELECT t.reference, 'taxpayer_reactivation', (h.recorded_at AT TIME ZONE 'UTC')::date,
       t.reference, h.actor, h.office, h.recorded_at, h.correlation_reference
FROM history_record h
JOIN taxpayer t ON t.reference = h.target
WHERE h.action = 'taxpayer_reactivated';

INSERT INTO taxpayer_activity
    (taxpayer, kind, activity_date, source, actor, office, recorded_at, correlation_reference)
SELECT t.reference, 'profile_change', (h.recorded_at AT TIME ZONE 'UTC')::date,
       a.reference, h.actor, h.office, h.recorded_at, h.correlation_reference
FROM history_record h
JOIN party_application a ON a.reference = h.target AND a.purpose = 'profile_amendment'
JOIN taxpayer t ON t.reference = a.taxpayer_ref
WHERE h.action = 'registration_completed' AND h.purpose = 'registration_completion';

-- +goose Down
DROP TABLE daily_run_state;
DROP TABLE taxpayer_dormancy_exception;
DROP TRIGGER IF EXISTS taxpayer_activity_no_mutation ON taxpayer_activity;
DROP FUNCTION IF EXISTS reject_taxpayer_activity_mutation();
DROP INDEX IF EXISTS taxpayer_activity_taxpayer_idx;
DROP TABLE taxpayer_activity;
ALTER TABLE taxpayer_status_decision DROP CONSTRAINT IF EXISTS taxpayer_status_decision_action_check;
ALTER TABLE taxpayer_status_decision
    ADD CONSTRAINT taxpayer_status_decision_action_check
    CHECK (action IN ('status_proposed', 'status_rejected', 'suspended', 'reactivated'));
