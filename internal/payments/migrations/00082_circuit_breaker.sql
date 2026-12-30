-- +goose Up
-- A commissioner may pause automatic refund approval or lower the automatic
-- band for one tax type or one risk lane. Lifting a breaker needs a second
-- commissioner's decision, so the lift request and decision are recorded on
-- the same row with the maker and checker kept apart.
CREATE SEQUENCE payments.circuit_breaker_reference_seq;
ALTER SEQUENCE payments.circuit_breaker_reference_seq OWNER TO civiclevy_owner;
GRANT USAGE, SELECT ON SEQUENCE payments.circuit_breaker_reference_seq
    TO civiclevy_payments_runtime;

CREATE TABLE payments.circuit_breaker (
    reference           text        PRIMARY KEY
        DEFAULT ('CBR-' || nextval('payments.circuit_breaker_reference_seq')),
    scope               text        NOT NULL CHECK (scope IN ('tax_type', 'lane')),
    target              text        NOT NULL CHECK (length(btrim(target)) > 0),
    kind                text        NOT NULL CHECK (kind IN ('pause', 'tighten')),
    automatic_band      text        NOT NULL DEFAULT '',
    reason              text        NOT NULL DEFAULT '',
    state               text        NOT NULL DEFAULT 'active'
        CHECK (state IN ('active', 'lift_requested', 'lifted')),
    raised_by           text        NOT NULL CHECK (length(btrim(raised_by)) > 0),
    raised_at           timestamptz NOT NULL,
    lift_requested_by   text        NOT NULL DEFAULT '',
    lift_requested_at   timestamptz,
    lift_decided_by     text        NOT NULL DEFAULT '',
    lift_decided_at     timestamptz,
    revision            integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    CONSTRAINT circuit_breaker_band_check CHECK (
        (kind = 'tighten' AND length(btrim(automatic_band)) > 0)
        OR (kind = 'pause' AND automatic_band = '')
    ),
    CONSTRAINT circuit_breaker_lift_check CHECK (
        (state = 'active'
            AND lift_requested_by = '' AND lift_requested_at IS NULL
            AND lift_decided_by = '' AND lift_decided_at IS NULL)
        OR (state = 'lift_requested'
            AND length(btrim(lift_requested_by)) > 0 AND lift_requested_at IS NOT NULL
            AND lift_decided_by = '' AND lift_decided_at IS NULL)
        OR (state = 'lifted'
            AND length(btrim(lift_requested_by)) > 0 AND lift_requested_at IS NOT NULL
            AND length(btrim(lift_decided_by)) > 0 AND lift_decided_at IS NOT NULL)
    ),
    CONSTRAINT circuit_breaker_two_person_check CHECK (
        lift_decided_by = '' OR lift_decided_by <> lift_requested_by
    )
);

CREATE UNIQUE INDEX circuit_breaker_open_scope_idx
    ON payments.circuit_breaker (scope, target)
    WHERE state <> 'lifted';

ALTER TABLE payments.circuit_breaker OWNER TO civiclevy_owner;
REVOKE ALL ON payments.circuit_breaker
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.circuit_breaker TO civiclevy_payments_runtime;
GRANT UPDATE (state, lift_requested_by, lift_requested_at,
              lift_decided_by, lift_decided_at, revision)
    ON payments.circuit_breaker TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.circuit_breaker;
DROP SEQUENCE payments.circuit_breaker_reference_seq;
