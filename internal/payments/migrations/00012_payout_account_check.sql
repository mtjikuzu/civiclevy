-- +goose Up
-- One payout account verification attempt. An officer records a bank letter
-- with its SHA-256 digest and a different officer confirms it; attempts are
-- counted per account and limited by the pack.
CREATE TABLE payments.payout_account_check (
    reference          text        PRIMARY KEY CHECK (length(btrim(reference)) > 0),
    account            text        NOT NULL REFERENCES payments.payout_account (reference),
    attempt            integer     NOT NULL CHECK (attempt >= 1),
    method             text        NOT NULL CHECK (method = 'bank_letter'),
    evidence_sha256    text        NOT NULL CHECK (evidence_sha256 ~ '^[0-9a-f]{64}$'),
    state              text        NOT NULL CHECK (state IN ('pending', 'verified', 'rejected')),
    maker              text        NOT NULL CHECK (length(btrim(maker)) > 0),
    checker            text        NOT NULL DEFAULT '' CHECK (checker = '' OR length(btrim(checker)) > 0),
    revision           integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    recorded_at        timestamptz NOT NULL,
    confirmed_at       timestamptz,
    CONSTRAINT payout_account_check_attempt_key UNIQUE (account, attempt),
    CHECK ((state = 'pending') = (checker = '')),
    CHECK ((state = 'pending') = (confirmed_at IS NULL)),
    CHECK (checker = '' OR checker <> maker)
);

CREATE UNIQUE INDEX payout_account_check_pending_idx
    ON payments.payout_account_check (account) WHERE state = 'pending';

ALTER TABLE payments.payout_account DROP CONSTRAINT payout_account_state_check;
ALTER TABLE payments.payout_account ADD CONSTRAINT payout_account_state_check
    CHECK (state IN ('unverified', 'verifying', 'verified', 'rejected', 'failed'));

ALTER TABLE payments.payout_account_check OWNER TO civiclevy_owner;
REVOKE ALL ON payments.payout_account_check FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE (state, checker, revision, confirmed_at)
    ON payments.payout_account_check TO civiclevy_payments_runtime;

-- +goose Down
UPDATE payments.payout_account SET state = 'unverified' WHERE state IN ('verifying', 'rejected');
ALTER TABLE payments.payout_account DROP CONSTRAINT payout_account_state_check;
ALTER TABLE payments.payout_account ADD CONSTRAINT payout_account_state_check
    CHECK (state IN ('unverified', 'verified', 'failed'));
DROP TABLE payments.payout_account_check;
