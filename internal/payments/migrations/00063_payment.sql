-- +goose Up
-- A recorded payment starts as received under one arrival identity: either a
-- provider and its reference, or a bank account and its entry reference. A
-- payment may carry more than one arrival identity as payment parts.
CREATE TABLE payments.payment (
    reference         text        PRIMARY KEY CHECK (length(btrim(reference)) > 0),
    state             text        NOT NULL CHECK (state IN ('received')),
    channel           text        NOT NULL CHECK (length(btrim(channel)) > 0),
    bank_account      text        NOT NULL CHECK (length(btrim(bank_account)) > 0),
    value_on          date        NOT NULL,
    amount_minor      bigint      NOT NULL CHECK (amount_minor > 0),
    currency          text        NOT NULL CHECK (length(btrim(currency)) > 0),
    fractional_digits integer     NOT NULL CHECK (fractional_digits >= 0),
    payer_reference   text        NOT NULL CHECK (length(btrim(payer_reference)) > 0),
    pack_version      text        NOT NULL CHECK (length(btrim(pack_version)) > 0),
    revision          integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at        timestamptz NOT NULL,
    updated_at        timestamptz NOT NULL
);

CREATE TABLE payments.payment_part (
    payment_reference text        NOT NULL REFERENCES payments.payment(reference),
    part_number       integer     NOT NULL CHECK (part_number >= 1),
    identity_kind     text        NOT NULL CHECK (identity_kind IN ('provider', 'bank_account')),
    provider          text,
    provider_reference text,
    bank_account      text,
    entry_reference   text,
    created_at        timestamptz NOT NULL,
    PRIMARY KEY (payment_reference, part_number),
    CHECK (
        (identity_kind = 'provider'
            AND provider IS NOT NULL AND length(btrim(provider)) > 0
            AND provider_reference IS NOT NULL AND length(btrim(provider_reference)) > 0
            AND bank_account IS NULL AND entry_reference IS NULL)
        OR
        (identity_kind = 'bank_account'
            AND bank_account IS NOT NULL AND length(btrim(bank_account)) > 0
            AND entry_reference IS NOT NULL AND length(btrim(entry_reference)) > 0
            AND provider IS NULL AND provider_reference IS NULL)
    )
);

CREATE UNIQUE INDEX payment_part_provider_identity_idx
    ON payments.payment_part (provider, provider_reference)
    WHERE identity_kind = 'provider';
CREATE UNIQUE INDEX payment_part_bank_identity_idx
    ON payments.payment_part (bank_account, entry_reference)
    WHERE identity_kind = 'bank_account';

ALTER TABLE payments.payment OWNER TO civiclevy_owner;
ALTER TABLE payments.payment_part OWNER TO civiclevy_owner;
REVOKE ALL ON payments.payment, payments.payment_part
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.payment, payments.payment_part
    TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.payment_part;
DROP TABLE payments.payment;
