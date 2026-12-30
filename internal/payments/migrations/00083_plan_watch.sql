-- +goose Up
-- A plan can enter grace when an instalment is unsettled after its due day.
-- It keeps its booked instalment references and approval attribution while
-- in grace, and each instalment records the local day its liability settled.
ALTER TABLE payments.plan
    DROP CONSTRAINT plan_state_check,
    DROP CONSTRAINT plan_approved_by_system_check,
    DROP CONSTRAINT plan_instalment_references_check,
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

ALTER TABLE payments.plan_instalment
    ADD COLUMN settled_on date;

UPDATE payments.plan_instalment i
SET settled_on = f.due_date
FROM payments.plan p
JOIN LATERAL unnest(p.instalment_liability_references) WITH ORDINALITY
    AS r(liability_reference, ordinal) ON true
JOIN payments.liability_fact f ON f.liability_reference = r.liability_reference
WHERE i.plan_reference = p.reference
  AND i.number = r.ordinal
  AND f.settlement = 'settled';

GRANT UPDATE ON payments.plan_instalment TO civiclevy_payments_runtime;

-- +goose Down
UPDATE payments.plan SET state = 'active' WHERE state = 'in_grace';

REVOKE UPDATE ON payments.plan_instalment FROM civiclevy_payments_runtime;
ALTER TABLE payments.plan_instalment
    DROP COLUMN settled_on;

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
