-- +goose Up
-- An agency's claim against a taxpayer refund. A refund officer records the
-- claim in proposed; a different officer approves it to active or rejects it.
-- Withdrawal is also recorded by two officers before the claim becomes final.
CREATE TABLE payments.agency_claim (
    reference                 text        PRIMARY KEY CHECK (length(btrim(reference)) > 0),
    agency                    text        NOT NULL CHECK (length(btrim(agency)) > 0),
    taxpayer                  text        NOT NULL CHECK (length(btrim(taxpayer)) > 0),
    amount_outstanding_minor  bigint      NOT NULL CHECK (amount_outstanding_minor > 0),
    basis                     text        NOT NULL CHECK (length(btrim(basis)) > 0),
    evidence_sha256           text        NOT NULL CHECK (evidence_sha256 ~ '^[0-9a-f]{64}$'),
    state                     text        NOT NULL CHECK (state IN ('proposed', 'active', 'rejected', 'withdrawn', 'satisfied')),
    maker                     text        NOT NULL CHECK (length(btrim(maker)) > 0),
    decided_by                text        NOT NULL DEFAULT '',
    withdrawal_requested_by   text        NOT NULL DEFAULT '',
    pack_version              text        NOT NULL CHECK (length(btrim(pack_version)) > 0),
    revision                  integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at                timestamptz NOT NULL,
    updated_at                timestamptz NOT NULL,
    CHECK (decided_by = '' OR decided_by <> maker),
    CHECK (state <> 'withdrawn' OR decided_by <> withdrawal_requested_by),
    CHECK (withdrawal_requested_by = '' OR state IN ('proposed', 'active', 'withdrawn'))
);

CREATE INDEX agency_claim_taxpayer_idx
    ON payments.agency_claim (taxpayer, created_at, reference);
CREATE INDEX agency_claim_agency_idx
    ON payments.agency_claim (agency, state);

ALTER TABLE payments.agency_claim OWNER TO civiclevy_owner;
REVOKE ALL ON payments.agency_claim FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT, UPDATE ON payments.agency_claim TO civiclevy_payments_runtime;
REVOKE DELETE, TRUNCATE ON payments.agency_claim FROM civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.agency_claim;
