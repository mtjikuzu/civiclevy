-- +goose Up
ALTER TABLE payments.payout_account
    DROP CONSTRAINT payout_account_state_check,
    ADD COLUMN replaces text REFERENCES payments.payout_account (reference),
    ADD COLUMN cooling_until date,
    ADD CONSTRAINT payout_account_state_check CHECK (state IN
        ('unverified', 'verifying', 'verified', 'rejected', 'failed', 'cooling_off', 'suspended', 'superseded')),
    ADD CONSTRAINT payout_account_cooling_check CHECK (
        (state IN ('cooling_off', 'suspended')) = (replaces IS NOT NULL)
        AND (state = 'cooling_off') = (cooling_until IS NOT NULL)
        AND replaces IS DISTINCT FROM reference
    );

CREATE UNIQUE INDEX payout_account_one_cooling ON payments.payout_account (taxpayer)
    WHERE state = 'cooling_off';
CREATE INDEX payout_account_due ON payments.payout_account (cooling_until, reference)
    WHERE state = 'cooling_off';

-- +goose Down
DROP INDEX payments.payout_account_due;
DROP INDEX payments.payout_account_one_cooling;
ALTER TABLE payments.payout_account DROP CONSTRAINT payout_account_cooling_check;
UPDATE payments.payout_account SET state = 'failed' WHERE state IN ('cooling_off', 'suspended', 'superseded');
ALTER TABLE payments.payout_account
    DROP CONSTRAINT payout_account_state_check,
    DROP COLUMN replaces,
    DROP COLUMN cooling_until,
    ADD CONSTRAINT payout_account_state_check CHECK (state IN ('unverified', 'verifying', 'verified', 'rejected', 'failed'));
