-- +goose Up
-- A plan approved with nothing to pay upfront starts activating straight away.
-- The refusal reason is shown on the draft the plan returns to, and a booked
-- plan holds one liability reference per instalment in schedule order.
ALTER TABLE payments.plan
    DROP CONSTRAINT plan_state_check,
    DROP CONSTRAINT plan_check1,
    ADD CONSTRAINT plan_state_check CHECK (state IN
        ('draft', 'pending_approval', 'approved', 'activating', 'active', 'rejected', 'withdrawn')),
    ADD COLUMN refusal_reason text CHECK (length(btrim(refusal_reason)) > 0),
    ADD COLUMN instalment_liability_references text[] NOT NULL DEFAULT '{}',
    ADD CONSTRAINT plan_approved_by_system_check CHECK (
        NOT approved_by_system
        OR (decided_by = '' AND state IN ('approved', 'activating', 'active'))
    ),
    ADD CONSTRAINT plan_draft_refusal_reason_check CHECK (
        refusal_reason IS NULL OR state = 'draft'
    ),
    ADD CONSTRAINT plan_instalment_references_check CHECK (
        array_position(instalment_liability_references, '') IS NULL
        AND array_position(instalment_liability_references, NULL::text) IS NULL
        AND cardinality(instalment_liability_references) =
            CASE WHEN state = 'active' THEN term_months ELSE 0 END
    );

-- +goose Down
ALTER TABLE payments.plan
    DROP CONSTRAINT plan_instalment_references_check,
    DROP CONSTRAINT plan_draft_refusal_reason_check,
    DROP CONSTRAINT plan_approved_by_system_check,
    DROP CONSTRAINT plan_state_check,
    DROP COLUMN instalment_liability_references,
    DROP COLUMN refusal_reason,
    ADD CONSTRAINT plan_state_check CHECK (state IN
        ('draft', 'pending_approval', 'approved', 'rejected', 'withdrawn')),
    ADD CONSTRAINT plan_check1 CHECK (approved_by_system = (state = 'approved' AND decided_by = ''));
