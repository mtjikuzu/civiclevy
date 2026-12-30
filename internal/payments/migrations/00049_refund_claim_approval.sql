-- +goose Up
ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_state_check,
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN
        ('submitted', 'verifying', 'reserved', 'refused', 'pending_approval', 'approved', 'rejected'));

DROP INDEX payments.refund_claim_open_taxpayer_idx;
CREATE UNIQUE INDEX refund_claim_open_taxpayer_idx ON payments.refund_claim(taxpayer)
    WHERE state IN ('submitted', 'verifying', 'reserved', 'pending_approval', 'approved');

CREATE TABLE payments.refund_claim_decision (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    claim_reference text NOT NULL REFERENCES payments.refund_claim(reference),
    approval_id bigint NOT NULL REFERENCES payments.approval(id),
    actor text NOT NULL CHECK (length(btrim(actor)) > 0),
    role text NOT NULL CHECK (length(btrim(role)) > 0),
    decision text NOT NULL CHECK (decision IN
        ('recommend', 'approve', 'reject', 'return_for_information')),
    rationale text NOT NULL CHECK (length(btrim(rationale)) > 0),
    decided_at timestamptz NOT NULL
);

CREATE UNIQUE INDEX refund_claim_decision_vote_key
    ON payments.refund_claim_decision(claim_reference, actor)
    WHERE decision IN ('approve', 'reject', 'return_for_information');

-- +goose StatementBegin
CREATE FUNCTION payments.guard_refund_claim_decision() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    author text;
    review_state text;
BEGIN
    SELECT maker, state INTO STRICT author, review_state
      FROM payments.approval WHERE id = NEW.approval_id FOR UPDATE;
    IF NEW.decision <> 'recommend' AND NEW.actor = author THEN
        RAISE EXCEPTION 'refund claim maker cannot decide' USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.decision <> 'recommend' AND review_state <> 'open' THEN
        RAISE EXCEPTION 'approval review is closed' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION payments.refund_claim_decision_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'refund_claim_decision is append-only';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER refund_claim_decision_guard BEFORE INSERT ON payments.refund_claim_decision
    FOR EACH ROW EXECUTE FUNCTION payments.guard_refund_claim_decision();
CREATE TRIGGER refund_claim_decision_no_mutation BEFORE UPDATE OR DELETE ON payments.refund_claim_decision
    FOR EACH ROW EXECUTE FUNCTION payments.refund_claim_decision_append_only();

ALTER TABLE payments.refund_claim_decision OWNER TO civiclevy_owner;
ALTER FUNCTION payments.guard_refund_claim_decision() OWNER TO civiclevy_owner;
ALTER FUNCTION payments.refund_claim_decision_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON payments.refund_claim_decision FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
REVOKE ALL ON FUNCTION payments.guard_refund_claim_decision(), payments.refund_claim_decision_append_only()
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
REVOKE ALL ON SEQUENCE payments.refund_claim_decision_id_seq
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;

GRANT SELECT, INSERT ON payments.refund_claim_decision TO civiclevy_payments_runtime;
GRANT USAGE, SELECT ON SEQUENCE payments.refund_claim_decision_id_seq TO civiclevy_payments_runtime;
GRANT EXECUTE ON FUNCTION payments.guard_refund_claim_decision(), payments.refund_claim_decision_append_only()
    TO civiclevy_payments_runtime;
GRANT UPDATE (maker) ON payments.approval TO civiclevy_payments_runtime;

-- +goose Down
REVOKE UPDATE (maker) ON payments.approval FROM civiclevy_payments_runtime;
DROP TABLE payments.refund_claim_decision;
DROP FUNCTION payments.guard_refund_claim_decision();
DROP FUNCTION payments.refund_claim_decision_append_only();
DROP INDEX payments.refund_claim_open_taxpayer_idx;
CREATE UNIQUE INDEX refund_claim_open_taxpayer_idx ON payments.refund_claim(taxpayer)
    WHERE state IN ('submitted', 'verifying', 'reserved');
ALTER TABLE payments.refund_claim
    DROP CONSTRAINT refund_claim_state_check,
    ADD CONSTRAINT refund_claim_state_check CHECK (state IN
        ('submitted', 'verifying', 'reserved', 'refused'));
