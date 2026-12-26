-- +goose Up
ALTER TABLE accounting.receipt
    ADD COLUMN fx_rate text CHECK (fx_rate::numeric > 0),
    ADD COLUMN settled_minor bigint CHECK (settled_minor > 0),
    ALTER COLUMN credit_id DROP NOT NULL,
    DROP CONSTRAINT receipt_state_check,
    ADD CONSTRAINT receipt_state_check CHECK (
        (state = 'applied' AND credit_id IS NOT NULL
            AND (original_currency IS NULL) = (fx_rate IS NULL))
        OR (state = 'suspense' AND credit_id IS NULL AND fx_rate IS NULL
            AND original_currency IS NOT NULL AND settled_minor IS NOT NULL
            AND amount_minor = settled_minor)
    );

-- +goose Down
ALTER TABLE accounting.receipt
    DROP CONSTRAINT receipt_state_check,
    ADD CONSTRAINT receipt_state_check CHECK (state = 'applied'),
    ALTER COLUMN credit_id SET NOT NULL,
    DROP COLUMN settled_minor,
    DROP COLUMN fx_rate;
