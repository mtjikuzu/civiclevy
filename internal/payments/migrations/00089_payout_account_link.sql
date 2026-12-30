-- +goose Up
-- A new account can be suspended for review when its blind index is shared
-- above the pack limit. That review suspension has no replaced account.
ALTER TABLE payments.payout_account DROP CONSTRAINT payout_account_cooling_check;
ALTER TABLE payments.payout_account ADD CONSTRAINT payout_account_cooling_check CHECK (
    (
        (state = 'cooling_off' AND replaces IS NOT NULL AND cooling_until IS NOT NULL)
        OR (state = 'suspended' AND cooling_until IS NULL)
        OR (state NOT IN ('cooling_off', 'suspended') AND replaces IS NULL AND cooling_until IS NULL)
    )
    AND replaces IS DISTINCT FROM reference
);

-- Named taxpayers approved by two officers to share one payout account blind
-- index. The count of distinct taxpayers sharing the index leaves out rows in
-- the approved state.
CREATE TABLE payments.payout_account_link (
    reference                 text        NOT NULL CHECK (length(btrim(reference)) > 0),
    account_reference         text        NOT NULL REFERENCES payments.payout_account (reference),
    account_identifier_index  text        NOT NULL CHECK (length(btrim(account_identifier_index)) > 0),
    taxpayer                  text        NOT NULL CHECK (length(btrim(taxpayer)) > 0),
    state                     text        NOT NULL CHECK (state IN ('pending', 'approved')),
    recorded_by               text        NOT NULL CHECK (length(btrim(recorded_by)) > 0),
    recorded_office           text        NOT NULL CHECK (length(btrim(recorded_office)) > 0),
    recorded_at               timestamptz NOT NULL,
    approved_by               text        CHECK (approved_by IS NULL OR length(btrim(approved_by)) > 0),
    approved_at               timestamptz,
    revision                  integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    PRIMARY KEY (reference, taxpayer),
    CHECK (
        (state = 'pending' AND approved_by IS NULL AND approved_at IS NULL)
        OR (state = 'approved' AND approved_by IS NOT NULL AND approved_at IS NOT NULL
            AND approved_by <> recorded_by)
    )
);

CREATE INDEX payout_account_link_index_idx
    ON payments.payout_account_link (account_identifier_index, taxpayer)
    WHERE state = 'approved';
CREATE INDEX payout_account_link_account_idx
    ON payments.payout_account_link (account_reference, reference);

ALTER TABLE payments.payout_account_link OWNER TO civiclevy_owner;
REVOKE ALL ON payments.payout_account_link FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON payments.payout_account_link TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.payout_account_link;
ALTER TABLE payments.payout_account DROP CONSTRAINT payout_account_cooling_check;
UPDATE payments.payout_account SET state = 'failed' WHERE state = 'suspended' AND replaces IS NULL;
ALTER TABLE payments.payout_account ADD CONSTRAINT payout_account_cooling_check CHECK (
    (state IN ('cooling_off', 'suspended')) = (replaces IS NOT NULL)
    AND (state = 'cooling_off') = (cooling_until IS NOT NULL)
    AND replaces IS DISTINCT FROM reference
);
