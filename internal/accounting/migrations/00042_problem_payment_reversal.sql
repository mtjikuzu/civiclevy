-- +goose Up
ALTER TABLE accounting.problem_payment
    DROP CONSTRAINT problem_payment_check1,
    ADD CONSTRAINT problem_payment_lifecycle CHECK (
        (state = 'reported' AND revision = 1 AND decided_by IS NULL AND reason = '')
        OR (state IN ('verified', 'closed') AND revision = 2 AND decided_by IS NOT NULL)
        OR (state = 'reversed' AND revision = 3 AND decided_by IS NOT NULL
            AND source_party = 'taxpayer' AND class IN ('dishonoured', 'fraudulent'))
    ),
    ALTER COLUMN audit_referral SET EXPRESSION AS
        (class = 'fraudulent' AND state IN ('verified', 'reversed'));

ALTER TABLE accounting.receipt
    DROP CONSTRAINT receipt_state_check,
    ADD CONSTRAINT receipt_state_check CHECK (
        ((state IN ('applied', 'reversed') AND credit_id IS NOT NULL)
            OR (state = 'suspense' AND credit_id IS NULL))
        AND ((original_currency IS NULL) = (fx_rate IS NULL)
            OR (fx_rate IS NULL AND settled_minor IS NOT NULL AND amount_minor = settled_minor))
    );

-- +goose Down
ALTER TABLE accounting.receipt
    DROP CONSTRAINT receipt_state_check,
    ADD CONSTRAINT receipt_state_check CHECK (
        ((state = 'applied' AND credit_id IS NOT NULL)
            OR (state = 'suspense' AND credit_id IS NULL))
        AND ((original_currency IS NULL) = (fx_rate IS NULL)
            OR (fx_rate IS NULL AND settled_minor IS NOT NULL AND amount_minor = settled_minor))
    );
ALTER TABLE accounting.problem_payment
    DROP CONSTRAINT problem_payment_lifecycle,
    ADD CONSTRAINT problem_payment_check1 CHECK (
        (state = 'reported' AND revision = 1 AND decided_by IS NULL AND reason = '')
        OR (state IN ('verified', 'closed') AND revision = 2 AND decided_by IS NOT NULL)
    ),
    ALTER COLUMN audit_referral SET EXPRESSION AS (class = 'fraudulent' AND state = 'verified');
