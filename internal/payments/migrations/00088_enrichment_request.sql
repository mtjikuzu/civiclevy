-- +goose Up
-- An outside enrichment check holds a green refund claim while its answer is
-- outstanding. The request records the answer route, the pack timeout action
-- and the instant the claim stops waiting.
CREATE SEQUENCE payments.enrichment_request_seq;

CREATE TABLE payments.enrichment_request (
    id              bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
    reference       text PRIMARY KEY DEFAULT ('ENR-' || nextval('payments.enrichment_request_seq')),
    claim_reference text NOT NULL REFERENCES payments.refund_claim(reference),
    tax_type        text NOT NULL CHECK (length(btrim(tax_type)) > 0),
    state           text NOT NULL CHECK (state IN ('sent', 'answered', 'expired')),
    answer          text CHECK (answer IN ('match', 'mismatch')),
    timeout_action  text NOT NULL CHECK (timeout_action IN ('release', 'hold')),
    requested_at    timestamptz NOT NULL,
    deadline_at     timestamptz NOT NULL,
    resolved_at     timestamptz,
    pack_version    text NOT NULL CHECK (length(btrim(pack_version)) > 0),
    revision        integer NOT NULL DEFAULT 1 CHECK (revision >= 1),
    CHECK (deadline_at > requested_at),
    CHECK ((state = 'sent') = (resolved_at IS NULL)),
    CHECK ((state = 'answered') = (answer IS NOT NULL)),
    CHECK (state = 'answered' OR answer IS NULL)
);

CREATE INDEX enrichment_request_due_idx
    ON payments.enrichment_request (deadline_at, id) WHERE state = 'sent';
CREATE UNIQUE INDEX enrichment_request_claim_sent_idx
    ON payments.enrichment_request (claim_reference) WHERE state = 'sent';

ALTER TABLE payments.enrichment_request OWNER TO civiclevy_owner;
ALTER SEQUENCE payments.enrichment_request_seq OWNER TO civiclevy_owner;
REVOKE ALL ON payments.enrichment_request
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
REVOKE ALL ON SEQUENCE payments.enrichment_request_seq,
    payments.enrichment_request_id_seq
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT USAGE, SELECT ON SEQUENCE payments.enrichment_request_seq,
    payments.enrichment_request_id_seq TO civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.enrichment_request TO civiclevy_payments_runtime;
GRANT UPDATE (state, answer, resolved_at, revision)
    ON payments.enrichment_request TO civiclevy_payments_runtime;
REVOKE DELETE, TRUNCATE ON payments.enrichment_request FROM civiclevy_payments_runtime;

-- A mismatch answer may move a green claim to amber, so the effective risk
-- lane can change once after the score is recorded.
GRANT UPDATE (lane) ON payments.risk_score TO civiclevy_payments_runtime;

-- +goose Down
REVOKE UPDATE (lane) ON payments.risk_score FROM civiclevy_payments_runtime;
DROP TABLE payments.enrichment_request;
DROP SEQUENCE payments.enrichment_request_seq;
