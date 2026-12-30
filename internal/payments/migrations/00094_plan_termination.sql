-- +goose Up
-- A plan can move from grace or from an officer's proposal into terminating
-- while a termination is decided and while Accounting unwinds it. A termination
-- records who proposed it, who decided it, and whether it arose from a default.
ALTER TABLE payments.plan
    DROP CONSTRAINT plan_state_check,
    DROP CONSTRAINT plan_approved_by_system_check,
    DROP CONSTRAINT plan_instalment_references_check,
    ADD CONSTRAINT plan_state_check CHECK (state IN
        ('draft', 'pending_approval', 'approved', 'activating', 'active', 'in_grace',
         'terminating', 'completed', 'terminated', 'rejected', 'withdrawn')),
    ADD CONSTRAINT plan_approved_by_system_check CHECK (
        NOT approved_by_system
        OR (decided_by = '' AND state IN
            ('approved', 'activating', 'active', 'in_grace', 'terminating', 'completed', 'terminated'))
    ),
    ADD CONSTRAINT plan_instalment_references_check CHECK (
        array_position(instalment_liability_references, '') IS NULL
        AND array_position(instalment_liability_references, NULL::text) IS NULL
        AND cardinality(instalment_liability_references) =
            CASE WHEN state IN ('active', 'in_grace', 'terminating', 'completed', 'terminated')
                THEN term_months ELSE 0 END
    );

CREATE TABLE payments.plan_termination (
    reference       text        PRIMARY KEY CHECK (length(btrim(reference)) > 0),
    plan_reference  text        NOT NULL REFERENCES payments.plan(reference),
    state           text        NOT NULL CHECK (state IN ('proposed', 'approved', 'rejected', 'cancelled')),
    defaulted       boolean     NOT NULL DEFAULT false,
    reason          text        CHECK (reason IS NULL OR length(btrim(reason)) > 0),
    decision_reason text        CHECK (decision_reason IS NULL OR length(btrim(decision_reason)) > 0),
    maker           text        NOT NULL CHECK (length(btrim(maker)) > 0),
    decided_by      text        NOT NULL DEFAULT '',
    approval_id     bigint      NOT NULL DEFAULT 0 CHECK (approval_id >= 0),
    revision        integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at      timestamptz NOT NULL,
    updated_at      timestamptz NOT NULL
);

CREATE INDEX plan_termination_plan_idx
    ON payments.plan_termination (plan_reference, created_at, reference);
CREATE UNIQUE INDEX plan_termination_open_plan_idx
    ON payments.plan_termination (plan_reference)
    WHERE state IN ('proposed', 'approved');

ALTER TABLE payments.plan_termination OWNER TO civiclevy_owner;
REVOKE ALL ON payments.plan_termination FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT, UPDATE ON payments.plan_termination TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.plan_termination;
UPDATE payments.plan SET state = 'active' WHERE state = 'terminating';
ALTER TABLE payments.plan
    DROP CONSTRAINT plan_instalment_references_check,
    DROP CONSTRAINT plan_approved_by_system_check,
    DROP CONSTRAINT plan_state_check,
    ADD CONSTRAINT plan_state_check CHECK (state IN
        ('draft', 'pending_approval', 'approved', 'activating', 'active', 'in_grace',
         'completed', 'terminated', 'rejected', 'withdrawn')),
    ADD CONSTRAINT plan_approved_by_system_check CHECK (
        NOT approved_by_system
        OR (decided_by = '' AND state IN
            ('approved', 'activating', 'active', 'in_grace', 'completed', 'terminated'))
    ),
    ADD CONSTRAINT plan_instalment_references_check CHECK (
        array_position(instalment_liability_references, '') IS NULL
        AND array_position(instalment_liability_references, NULL::text) IS NULL
        AND cardinality(instalment_liability_references) =
            CASE WHEN state IN ('active', 'in_grace', 'completed', 'terminated')
                THEN term_months ELSE 0 END
    );
