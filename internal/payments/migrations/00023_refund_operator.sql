-- +goose Up
-- A refund operator register entry. The licence and bond must both be current
-- before an operator may submit claims, and the disclosed commission may not
-- exceed the pack's cap.
CREATE TABLE payments.refund_operator (
    reference          text        PRIMARY KEY CHECK (length(btrim(reference)) > 0),
    principal          text        NOT NULL CHECK (length(btrim(principal)) > 0),
    licence_number     text        NOT NULL CHECK (length(btrim(licence_number)) > 0),
    licence_valid_until date       NOT NULL,
    bond_amount_minor  bigint      NOT NULL CHECK (bond_amount_minor > 0),
    bond_expires_on    date        NOT NULL,
    commission         text        NOT NULL CHECK (commission ~ '^[0-9]+(\.[0-9]+)?$'),
    pack_version       text        NOT NULL CHECK (length(btrim(pack_version)) > 0),
    revision           integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at         timestamptz NOT NULL,
    updated_at         timestamptz NOT NULL
);

CREATE INDEX refund_operator_principal_idx
    ON payments.refund_operator (principal);

ALTER TABLE payments.refund_operator OWNER TO civiclevy_owner;
REVOKE ALL ON payments.refund_operator FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON payments.refund_operator TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.refund_operator;
