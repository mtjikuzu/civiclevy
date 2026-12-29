-- +goose Up
-- A plan request pins one simulated schedule, the covered past-due liabilities
-- and their amounts oldest due day first, and the down payment with each
-- covered liability's share.
CREATE TABLE payments.plan (
    reference                text        PRIMARY KEY CHECK (length(btrim(reference)) > 0),
    account_reference        text        NOT NULL CHECK (length(btrim(account_reference)) > 0),
    registration_reference   text        NOT NULL CHECK (length(btrim(registration_reference)) > 0),
    taxpayer_reference       text        NOT NULL CHECK (length(btrim(taxpayer_reference)) > 0),
    tax_type                 text        NOT NULL CHECK (length(btrim(tax_type)) > 0),
    currency                 text        NOT NULL CHECK (length(btrim(currency)) > 0),
    fractional_digits        integer     NOT NULL CHECK (fractional_digits >= 0),
    track                    text        NOT NULL CHECK (length(btrim(track)) > 0),
    term_months              integer     NOT NULL CHECK (term_months >= 1),
    method                   text        NOT NULL CHECK (length(btrim(method)) > 0),
    arrears_minor            bigint      NOT NULL CHECK (arrears_minor > 0),
    down_payment_minor       bigint      NOT NULL CHECK (down_payment_minor >= 0),
    not_yet_due_minor        bigint      NOT NULL CHECK (not_yet_due_minor >= 0),
    accepted_terms           boolean     NOT NULL CHECK (accepted_terms),
    terms_sha256             text        NOT NULL CHECK (terms_sha256 ~ '^[0-9a-f]{64}$'),
    state                    text        NOT NULL CHECK (state IN ('draft', 'pending_approval', 'approved', 'rejected', 'withdrawn')),
    maker                    text        NOT NULL CHECK (length(btrim(maker)) > 0),
    approved_by_system       boolean     NOT NULL DEFAULT false,
    decided_by               text        NOT NULL DEFAULT '',
    rejection_reason         text        NOT NULL DEFAULT '',
    approval_id              bigint      NOT NULL DEFAULT 0 CHECK (approval_id >= 0),
    pack_version             text        NOT NULL CHECK (length(btrim(pack_version)) > 0),
    revision                 integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at               timestamptz NOT NULL,
    updated_at               timestamptz NOT NULL,
    CHECK (down_payment_minor <= arrears_minor),
    CHECK (approved_by_system = (state = 'approved' AND decided_by = '')),
    CHECK (decided_by = '' OR decided_by <> maker),
    CHECK (state <> 'rejected' OR (decided_by <> '' AND length(btrim(rejection_reason)) > 0))
);

CREATE INDEX plan_account_idx
    ON payments.plan (account_reference, created_at, reference);
CREATE INDEX plan_taxpayer_idx
    ON payments.plan (taxpayer_reference, state);

CREATE TABLE payments.plan_cover (
    plan_reference      text    NOT NULL REFERENCES payments.plan(reference),
    ordinal             integer NOT NULL CHECK (ordinal >= 1),
    liability_reference text    NOT NULL CHECK (length(btrim(liability_reference)) > 0),
    due_date            date    NOT NULL,
    amount_minor        bigint  NOT NULL CHECK (amount_minor > 0),
    down_payment_minor  bigint  NOT NULL CHECK (down_payment_minor >= 0),
    open_by_component   jsonb   NOT NULL CHECK (jsonb_typeof(open_by_component) = 'object'),
    PRIMARY KEY (plan_reference, ordinal),
    UNIQUE (plan_reference, liability_reference),
    CHECK (down_payment_minor <= amount_minor)
);

CREATE TABLE payments.plan_instalment (
    plan_reference text   NOT NULL REFERENCES payments.plan(reference),
    number         integer NOT NULL CHECK (number >= 1),
    due_date       date   NOT NULL,
    capital_minor  bigint NOT NULL CHECK (capital_minor >= 0),
    interest_minor bigint NOT NULL CHECK (interest_minor >= 0),
    PRIMARY KEY (plan_reference, number)
);

ALTER TABLE payments.plan OWNER TO civiclevy_owner;
ALTER TABLE payments.plan_cover OWNER TO civiclevy_owner;
ALTER TABLE payments.plan_instalment OWNER TO civiclevy_owner;
REVOKE ALL ON payments.plan, payments.plan_cover, payments.plan_instalment
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT, UPDATE ON payments.plan TO civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.plan_cover, payments.plan_instalment TO civiclevy_payments_runtime;
REVOKE DELETE, TRUNCATE ON payments.plan, payments.plan_cover, payments.plan_instalment
    FROM civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.plan_instalment;
DROP TABLE payments.plan_cover;
DROP TABLE payments.plan;
