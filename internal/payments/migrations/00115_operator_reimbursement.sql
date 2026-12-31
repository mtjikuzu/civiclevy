-- +goose Up
-- An operator that has paid its travellers asks for one reimbursement over a
-- list of its validated claims. Each claim is locked to one reimbursement and
-- receives its own share of the single payout instruction.
ALTER TABLE payments.tourist_claim
    ADD COLUMN operator_principal text NOT NULL DEFAULT ''
        CHECK (length(operator_principal) = 0 OR length(btrim(operator_principal)) > 0);

CREATE SEQUENCE payments.operator_reimbursement_reference_seq;
ALTER SEQUENCE payments.operator_reimbursement_reference_seq OWNER TO civiclevy_owner;

CREATE TABLE payments.operator_reimbursement (
    reference                text        PRIMARY KEY
        DEFAULT ('ORR-' || nextval('payments.operator_reimbursement_reference_seq')),
    operator                 text        NOT NULL REFERENCES payments.refund_operator (reference),
    submitted_by             text        NOT NULL CHECK (length(btrim(submitted_by)) > 0),
    payout_account_reference text        NOT NULL REFERENCES payments.payout_account (reference),
    total_minor              bigint      NOT NULL CHECK (total_minor > 0),
    currency                 text        NOT NULL CHECK (length(btrim(currency)) > 0),
    fractional_digits        integer     NOT NULL CHECK (fractional_digits >= 0),
    state                    text        NOT NULL CHECK (state IN ('pending', 'confirmed')),
    confirmed_at             timestamptz,
    revision                 integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at               timestamptz NOT NULL,
    CHECK ((state = 'confirmed') = (confirmed_at IS NOT NULL))
);

CREATE INDEX operator_reimbursement_operator_idx
    ON payments.operator_reimbursement (operator, created_at DESC, reference DESC);

CREATE TABLE payments.operator_reimbursement_claim (
    reimbursement text    NOT NULL REFERENCES payments.operator_reimbursement (reference),
    line_number   integer NOT NULL CHECK (line_number > 0),
    claim         text    NOT NULL UNIQUE REFERENCES payments.tourist_claim (reference),
    amount_minor  bigint  NOT NULL CHECK (amount_minor > 0),
    PRIMARY KEY (reimbursement, line_number)
);

ALTER TABLE payments.payout_instruction
    DROP CONSTRAINT payout_instruction_one_claim,
    ADD COLUMN operator_reimbursement_reference text
        REFERENCES payments.operator_reimbursement (reference),
    ADD CONSTRAINT payout_instruction_one_claim CHECK (
        (claim_reference IS NOT NULL)::integer
        + (tourist_claim_reference IS NOT NULL)::integer
        + (operator_reimbursement_reference IS NOT NULL)::integer = 1
    );

CREATE UNIQUE INDEX payout_instruction_live_operator_reimbursement_idx
    ON payments.payout_instruction (operator_reimbursement_reference)
    WHERE state <> 'withdrawn' AND operator_reimbursement_reference IS NOT NULL;

ALTER TABLE payments.operator_reimbursement OWNER TO civiclevy_owner;
ALTER TABLE payments.operator_reimbursement_claim OWNER TO civiclevy_owner;
REVOKE ALL ON payments.operator_reimbursement, payments.operator_reimbursement_claim
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
REVOKE ALL ON SEQUENCE payments.operator_reimbursement_reference_seq
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.operator_reimbursement, payments.operator_reimbursement_claim
    TO civiclevy_payments_runtime;
GRANT UPDATE (state, confirmed_at, revision)
    ON payments.operator_reimbursement TO civiclevy_payments_runtime;
GRANT USAGE, SELECT ON SEQUENCE payments.operator_reimbursement_reference_seq
    TO civiclevy_payments_runtime;

-- +goose Down
DROP INDEX payments.payout_instruction_live_operator_reimbursement_idx;
ALTER TABLE payments.payout_instruction
    DROP CONSTRAINT payout_instruction_one_claim,
    DROP COLUMN operator_reimbursement_reference,
    ADD CONSTRAINT payout_instruction_one_claim CHECK (
        (claim_reference IS NOT NULL) <> (tourist_claim_reference IS NOT NULL)
    );
DROP TABLE payments.operator_reimbursement_claim;
DROP TABLE payments.operator_reimbursement;
DROP SEQUENCE payments.operator_reimbursement_reference_seq;
ALTER TABLE payments.tourist_claim DROP COLUMN operator_principal;
