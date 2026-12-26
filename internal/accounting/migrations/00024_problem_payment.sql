-- +goose Up
CREATE TABLE accounting.problem_payment (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    problem_reference text GENERATED ALWAYS AS ('PP-' || id::text) STORED UNIQUE,
    receipt_id bigint NOT NULL REFERENCES accounting.receipt(id),
    class text NOT NULL CHECK (class IN ('dishonoured', 'unclaimed', 'written_back', 'fraudulent')),
    source_party text NOT NULL CHECK (source_party IN ('authority', 'taxpayer')),
    reported_by text NOT NULL CHECK (btrim(reported_by) <> ''),
    decided_by text CHECK (btrim(decided_by) <> '' AND decided_by <> reported_by),
    state text NOT NULL DEFAULT 'reported',
    revision integer NOT NULL DEFAULT 1,
    reason text NOT NULL DEFAULT '',
    audit_referral boolean GENERATED ALWAYS AS (class = 'fraudulent' AND state = 'verified') STORED,
    CHECK ((state = 'reported' AND revision = 1 AND decided_by IS NULL AND reason = '')
        OR (state IN ('verified', 'closed') AND revision = 2 AND decided_by IS NOT NULL)),
    CHECK (state <> 'closed' OR reason ~ '[^[:space:]]')
);

-- A sender retry can have a fresh CloudEvent ID for the same bank evidence.
CREATE UNIQUE INDEX payment_problem_evidence ON accounting.problem_payment
    (receipt_id, class, source_party) WHERE reported_by = 'urn:civiclevy:payments';

ALTER TABLE accounting.problem_payment OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.problem_payment FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT, UPDATE (state, revision, decided_by, reason)
    ON accounting.problem_payment TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.problem_payment;
