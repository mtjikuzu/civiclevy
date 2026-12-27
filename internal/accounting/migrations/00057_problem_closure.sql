-- +goose Up
ALTER TABLE accounting.problem_payment
    ADD COLUMN evidence text NOT NULL DEFAULT '',
    ADD COLUMN closed_by text CHECK (closed_by ~ '[^[:space:]]' AND closed_by <> reported_by),
    DROP CONSTRAINT problem_payment_lifecycle,
    ADD CONSTRAINT problem_payment_lifecycle CHECK (
        (state = 'reported' AND revision = 1 AND decided_by IS NULL AND length(reason) = 0)
        OR (state IN ('verified', 'closed') AND revision = 2 AND decided_by IS NOT NULL)
        OR (state = 'reversed' AND revision = 3 AND decided_by IS NOT NULL
            AND source_party = 'taxpayer' AND class IN ('dishonoured', 'fraudulent'))
        OR (state = 'closed' AND decided_by IS NOT NULL AND (
            (revision = 3 AND (class = 'unclaimed'
                OR (source_party = 'authority' AND class IN ('dishonoured', 'fraudulent'))))
            OR (revision = 4 AND source_party = 'taxpayer' AND class IN ('dishonoured', 'fraudulent'))
        ))
    ),
    ADD CONSTRAINT problem_payment_closer CHECK (
        (closed_by IS NOT NULL) = (state = 'closed' AND revision > 2)
        AND (class <> 'fraudulent' OR closed_by IS NULL OR closed_by <> decided_by)
    ),
    -- Earlier dismissals have no evidence field. Enforce it on new decisions.
    ADD CONSTRAINT problem_payment_evidence CHECK (
        state <> 'closed' OR class NOT IN ('unclaimed', 'fraudulent') OR evidence ~ '[^[:space:]]'
    ) NOT VALID;

GRANT UPDATE (evidence, closed_by) ON accounting.problem_payment TO civiclevy_accounting_runtime;

-- +goose Down
ALTER TABLE accounting.problem_payment
    DROP CONSTRAINT problem_payment_evidence,
    DROP CONSTRAINT problem_payment_closer,
    DROP CONSTRAINT problem_payment_lifecycle,
    DROP COLUMN closed_by,
    DROP COLUMN evidence,
    ADD CONSTRAINT problem_payment_lifecycle CHECK (
        (state = 'reported' AND revision = 1 AND decided_by IS NULL AND length(reason) = 0)
        OR (state IN ('verified', 'closed') AND revision = 2 AND decided_by IS NOT NULL)
        OR (state = 'reversed' AND revision = 3 AND decided_by IS NOT NULL
            AND source_party = 'taxpayer' AND class IN ('dishonoured', 'fraudulent'))
    );
