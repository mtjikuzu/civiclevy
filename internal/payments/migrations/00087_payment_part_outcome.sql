-- +goose Up
-- Each cleared payment part records where the ledger applied it. Allocation
-- lines name the liability components the ledger cleared; a suspense
-- clearance can arrive before the held outcome that names its part, so
-- clearances are stored by suspense reference until matched.
CREATE TABLE payments.payment_part_outcome (
    reference          text        PRIMARY KEY CHECK (length(btrim(reference)) > 0),
    payment_reference  text        NOT NULL REFERENCES payments.payment(reference),
    part_number        integer     NOT NULL CHECK (part_number >= 1),
    amount_minor       bigint      NOT NULL CHECK (amount_minor > 0),
    state              text        NOT NULL CHECK (state IN
        ('pending', 'allocated', 'held', 'cleared', 'refused')),
    account_reference  text        CHECK (account_reference IS NULL OR length(btrim(account_reference)) > 0),
    suspense_reference text        UNIQUE CHECK (suspense_reference IS NULL OR length(btrim(suspense_reference)) > 0),
    journal_reference  text        CHECK (journal_reference IS NULL OR length(btrim(journal_reference)) > 0),
    unspent_credit_minor bigint    CHECK (unspent_credit_minor IS NULL OR unspent_credit_minor >= 0),
    reason             text        CHECK (reason IS NULL OR length(btrim(reason)) > 0),
    revision           integer     NOT NULL DEFAULT 1 CHECK (revision > 0),
    updated_at         timestamptz NOT NULL,
    UNIQUE (payment_reference, part_number)
);

CREATE TABLE payments.payment_part_allocation (
    payment_reference  text    NOT NULL,
    part_number        integer NOT NULL CHECK (part_number >= 1),
    line_number        integer NOT NULL CHECK (line_number >= 1),
    liability_reference text   NOT NULL CHECK (length(btrim(liability_reference)) > 0),
    component          text    NOT NULL CHECK (length(btrim(component)) > 0),
    amount_minor       bigint  NOT NULL CHECK (amount_minor > 0),
    PRIMARY KEY (payment_reference, part_number, line_number),
    FOREIGN KEY (payment_reference, part_number)
        REFERENCES payments.payment_part_outcome (payment_reference, part_number)
);

CREATE TABLE payments.payment_suspense_clearance (
    suspense_reference text        PRIMARY KEY CHECK (length(btrim(suspense_reference)) > 0),
    account_reference  text        NOT NULL CHECK (length(btrim(account_reference)) > 0),
    journal_reference  text        NOT NULL CHECK (length(btrim(journal_reference)) > 0),
    created_at         timestamptz NOT NULL
);

ALTER TABLE payments.payment_part_outcome OWNER TO civiclevy_owner;
ALTER TABLE payments.payment_part_allocation OWNER TO civiclevy_owner;
ALTER TABLE payments.payment_suspense_clearance OWNER TO civiclevy_owner;
REVOKE ALL ON payments.payment_part_outcome, payments.payment_part_allocation,
    payments.payment_suspense_clearance FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT, UPDATE ON payments.payment_part_outcome TO civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.payment_part_allocation,
    payments.payment_suspense_clearance TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.payment_suspense_clearance;
DROP TABLE payments.payment_part_allocation;
DROP TABLE payments.payment_part_outcome;
