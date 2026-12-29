-- +goose Up
-- A taxpayer's payout account. The full identifier is sealed with the
-- protected key; only its blind index, last four characters and length stay
-- alongside the ciphertext for lookup and masked reads.
CREATE TABLE payments.payout_account (
    reference                     text        PRIMARY KEY CHECK (length(btrim(reference)) > 0),
    taxpayer                      text        NOT NULL CHECK (length(btrim(taxpayer)) > 0),
    holder_name                   text        NOT NULL CHECK (length(btrim(holder_name)) > 0),
    account_identifier_cipher     bytea       NOT NULL CHECK (octet_length(account_identifier_cipher) > 0),
    account_identifier_index      text        NOT NULL CHECK (length(btrim(account_identifier_index)) > 0),
    account_identifier_last_four  text        NOT NULL CHECK (length(account_identifier_last_four) BETWEEN 1 AND 4),
    account_identifier_length     integer     NOT NULL CHECK (account_identifier_length >= 1),
    state                         text        NOT NULL CHECK (state IN ('unverified', 'verified', 'failed')),
    step_up_reference             text        NOT NULL CHECK (length(btrim(step_up_reference)) > 0),
    pack_version                  text        NOT NULL CHECK (length(btrim(pack_version)) > 0),
    revision                      integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at                    timestamptz NOT NULL,
    updated_at                    timestamptz NOT NULL,
    CHECK (account_identifier_length >= length(account_identifier_last_four))
);

CREATE INDEX payout_account_taxpayer_idx
    ON payments.payout_account (taxpayer, created_at, reference);
CREATE INDEX payout_account_identifier_idx
    ON payments.payout_account (account_identifier_index);
CREATE INDEX payout_account_taxpayer_identifier_idx
    ON payments.payout_account (taxpayer, account_identifier_index);

ALTER TABLE payments.payout_account OWNER TO civiclevy_owner;
REVOKE ALL ON payments.payout_account FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON payments.payout_account TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.payout_account;
