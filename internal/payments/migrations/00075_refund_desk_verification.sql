-- +goose Up
-- Desk verification records the officer's verification outcome with its
-- evidence digest and the effective risk lane. A lower-lane override needs a
-- first officer to propose it and a second officer to agree.
CREATE TABLE payments.refund_verification_outcome (
    id                bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    claim_reference   text        NOT NULL REFERENCES payments.refund_claim(reference),
    recommendation    text        NOT NULL CHECK (recommendation IN ('approve', 'reduce', 'reject')),
    evidence_sha256   text        NOT NULL CHECK (evidence_sha256 ~ '^[0-9a-f]{64}$'),
    rationale         text        NOT NULL DEFAULT '' CHECK (length(rationale) = 0 OR length(btrim(rationale)) > 0),
    lane              text        NOT NULL CHECK (lane IN ('green', 'amber', 'red')),
    actor             text        NOT NULL CHECK (length(btrim(actor)) > 0),
    role              text        NOT NULL CHECK (length(btrim(role)) > 0),
    pack_version      text        NOT NULL CHECK (length(btrim(pack_version)) > 0),
    recorded_at       timestamptz NOT NULL
);

CREATE INDEX refund_verification_outcome_claim_idx
    ON payments.refund_verification_outcome (claim_reference, id);

CREATE TABLE payments.refund_lane_override (
    id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    claim_reference  text        NOT NULL REFERENCES payments.refund_claim(reference),
    from_lane        text        NOT NULL CHECK (from_lane IN ('green', 'amber', 'red')),
    to_lane          text        NOT NULL CHECK (to_lane IN ('green', 'amber', 'red')),
    score            integer     NOT NULL CHECK (score BETWEEN 0 AND 100),
    rationale        text        NOT NULL CHECK (length(btrim(rationale)) > 0),
    requested_by     text        NOT NULL CHECK (length(btrim(requested_by)) > 0),
    requested_at     timestamptz NOT NULL,
    confirmed_by     text        NOT NULL DEFAULT '',
    confirmed_at     timestamptz,
    state            text        NOT NULL CHECK (state IN ('pending', 'confirmed')),
    pack_version     text        NOT NULL CHECK (length(btrim(pack_version)) > 0),
    CHECK (from_lane <> to_lane),
    CHECK ((state = 'pending' AND confirmed_by = '' AND confirmed_at IS NULL)
        OR (state = 'confirmed' AND length(btrim(confirmed_by)) > 0
            AND confirmed_at IS NOT NULL AND confirmed_by <> requested_by))
);

CREATE UNIQUE INDEX refund_lane_override_pending_idx
    ON payments.refund_lane_override (claim_reference) WHERE state = 'pending';
CREATE INDEX refund_lane_override_claim_idx
    ON payments.refund_lane_override (claim_reference, id);

ALTER TABLE payments.refund_verification_outcome OWNER TO civiclevy_owner;
ALTER TABLE payments.refund_lane_override OWNER TO civiclevy_owner;
REVOKE ALL ON payments.refund_verification_outcome, payments.refund_lane_override
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
REVOKE ALL ON SEQUENCE payments.refund_verification_outcome_id_seq,
    payments.refund_lane_override_id_seq
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT USAGE, SELECT ON SEQUENCE payments.refund_verification_outcome_id_seq,
    payments.refund_lane_override_id_seq TO civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.refund_verification_outcome TO civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.refund_lane_override TO civiclevy_payments_runtime;
GRANT UPDATE (state, confirmed_by, confirmed_at)
    ON payments.refund_lane_override TO civiclevy_payments_runtime;
REVOKE UPDATE, DELETE, TRUNCATE ON payments.refund_verification_outcome FROM civiclevy_payments_runtime;
REVOKE DELETE, TRUNCATE ON payments.refund_lane_override FROM civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.refund_lane_override;
DROP TABLE payments.refund_verification_outcome;
