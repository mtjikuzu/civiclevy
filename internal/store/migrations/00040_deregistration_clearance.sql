-- +goose Up
-- Daily recheck state and independently recorded gate outcomes for a
-- pending deregistration clearance case. The case is the terminal taxpayer
-- status request; tasks reuse clearance_case/task_notice and owner notices
-- reuse the outbox.
CREATE TABLE deregistration_clearance (
    case_ref          text        PRIMARY KEY REFERENCES taxpayer_status_request(reference) ON DELETE CASCADE,
    taxpayer          text        NOT NULL REFERENCES taxpayer(reference),
    state             text        NOT NULL CHECK (state IN ('blocked', 'cleared')),
    closure_blocked   boolean     NOT NULL DEFAULT true,
    blocking_reasons  text[]      NOT NULL DEFAULT '{}'::text[],
    revision          integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    last_evaluated_at timestamptz NOT NULL,
    created_at        timestamptz NOT NULL,
    updated_at        timestamptz NOT NULL
);

CREATE INDEX deregistration_clearance_taxpayer_idx
    ON deregistration_clearance (taxpayer, updated_at, case_ref);

CREATE TABLE deregistration_clearance_gate (
    case_ref     text        NOT NULL REFERENCES deregistration_clearance(case_ref) ON DELETE CASCADE,
    gate_kind    text        NOT NULL CHECK (gate_kind IN ('open_cases', 'unposted_returns', 'balances')),
    outcome      text        NOT NULL CHECK (outcome IN ('pending', 'passed', 'failed', 'escalated')),
    reason       text        NOT NULL DEFAULT '',
    detail       jsonb       NOT NULL DEFAULT '{}'::jsonb,
    evaluated_at timestamptz,
    PRIMARY KEY (case_ref, gate_kind),
    CONSTRAINT deregistration_clearance_gate_detail_object
        CHECK (jsonb_typeof(detail) = 'object')
);

CREATE TABLE deregistration_refund_request (
    reference    text        PRIMARY KEY CHECK (length(reference) > 0),
    case_ref     text        NOT NULL REFERENCES taxpayer_status_request(reference) ON DELETE CASCADE,
    taxpayer     text        NOT NULL REFERENCES taxpayer(reference),
    tax_type     text        NOT NULL CHECK (length(tax_type) > 0),
    amount       text        NOT NULL CHECK (length(amount) > 0),
    currency     text        NOT NULL DEFAULT '',
    state        text        NOT NULL CHECK (state IN ('requested', 'confirmed', 'rejected')),
    confirmed_at timestamptz,
    created_at   timestamptz NOT NULL,
    updated_at   timestamptz NOT NULL,
    CONSTRAINT deregistration_refund_request_case_type_key UNIQUE (case_ref, tax_type),
    CONSTRAINT deregistration_refund_request_confirmation_check CHECK (
        (state = 'confirmed' AND confirmed_at IS NOT NULL)
        OR (state <> 'confirmed' AND confirmed_at IS NULL)
    )
);

CREATE INDEX deregistration_refund_request_case_idx
    ON deregistration_refund_request (case_ref, created_at, reference);

-- +goose Down
DROP INDEX IF EXISTS deregistration_refund_request_case_idx;
DROP TABLE IF EXISTS deregistration_refund_request;
DROP TABLE IF EXISTS deregistration_clearance_gate;
DROP INDEX IF EXISTS deregistration_clearance_taxpayer_idx;
DROP TABLE IF EXISTS deregistration_clearance;
