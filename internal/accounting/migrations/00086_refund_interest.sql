-- +goose Up
-- amount_minor includes the interest already moved into the payable.
ALTER TABLE accounting.refund_payable
    ADD COLUMN interest_minor bigint NOT NULL DEFAULT 0 CHECK (interest_minor >= 0 AND interest_minor < amount_minor),
    ADD COLUMN delay_days integer NOT NULL DEFAULT 0 CHECK (delay_days >= 0),
    ADD COLUMN interest_from date,
    ADD CONSTRAINT refund_interest_period CHECK (
        (delay_days = 0 AND interest_from IS NULL AND interest_minor = 0)
        OR (delay_days > 0 AND interest_from IS NOT NULL)
    );

GRANT UPDATE (amount_minor, interest_minor, delay_days, interest_from, revision)
    ON accounting.refund_payable TO civiclevy_accounting_runtime;

-- +goose Down
REVOKE UPDATE (amount_minor) ON accounting.refund_payable FROM civiclevy_accounting_runtime;
ALTER TABLE accounting.refund_payable
    DROP COLUMN interest_minor,
    DROP COLUMN delay_days,
    DROP COLUMN interest_from;
