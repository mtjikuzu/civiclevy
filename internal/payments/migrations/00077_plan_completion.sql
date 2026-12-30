-- +goose Up
-- A plan can settle while active or in grace and then completes. A terminated
-- plan keeps its instalment references and records the accelerated amount.
ALTER TABLE payments.plan
    DROP CONSTRAINT plan_state_check,
    DROP CONSTRAINT plan_approved_by_system_check,
    DROP CONSTRAINT plan_instalment_references_check,
    ADD COLUMN accelerated_amount_minor bigint
        CHECK (accelerated_amount_minor IS NULL OR accelerated_amount_minor >= 0),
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
    ),
    ADD CONSTRAINT plan_accelerated_amount_check CHECK (
        state <> 'terminated' OR accelerated_amount_minor IS NOT NULL
    );

-- +goose Down
ALTER TABLE payments.plan
    DROP CONSTRAINT plan_accelerated_amount_check,
    DROP CONSTRAINT plan_instalment_references_check,
    DROP CONSTRAINT plan_approved_by_system_check,
    DROP CONSTRAINT plan_state_check,
    DROP COLUMN accelerated_amount_minor,
    ADD CONSTRAINT plan_state_check CHECK (state IN
        ('draft', 'pending_approval', 'approved', 'activating', 'active', 'rejected', 'withdrawn')),
    ADD CONSTRAINT plan_approved_by_system_check CHECK (
        NOT approved_by_system
        OR (decided_by = '' AND state IN ('approved', 'activating', 'active'))
    ),
    ADD CONSTRAINT plan_instalment_references_check CHECK (
        array_position(instalment_liability_references, '') IS NULL
        AND array_position(instalment_liability_references, NULL::text) IS NULL
        AND cardinality(instalment_liability_references) =
            CASE WHEN state = 'active' THEN term_months ELSE 0 END
    );
