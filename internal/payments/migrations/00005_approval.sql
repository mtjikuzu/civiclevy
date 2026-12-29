-- +goose Up
-- One review record per reviewed Payments target. The pinned schedule holds
-- the selected chain, amount, pack edition and pack checksum so later pack
-- changes cannot reroute an open review.
CREATE TABLE payments.approval (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    target_kind text NOT NULL CHECK (length(btrim(target_kind)) > 0),
    target_reference text NOT NULL CHECK (length(btrim(target_reference)) > 0),
    maker text NOT NULL CHECK (length(btrim(maker)) > 0),
    state text NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'closed')),
    pinned_schedule jsonb NOT NULL CHECK (jsonb_typeof(pinned_schedule) = 'object'),
    opened_at timestamptz NOT NULL DEFAULT now(),
    closed_at timestamptz,
    CHECK ((state = 'open') = (closed_at IS NULL)),
    CONSTRAINT approval_target_key UNIQUE (target_kind, target_reference)
);

CREATE TABLE payments.approval_vote (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    approval_id bigint NOT NULL REFERENCES payments.approval(id),
    role text NOT NULL CHECK (length(btrim(role)) > 0),
    actor text NOT NULL CHECK (length(btrim(actor)) > 0),
    voted_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT approval_vote_actor_key UNIQUE (approval_id, actor)
);

-- +goose StatementBegin
CREATE FUNCTION payments.guard_approval_vote() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    author text;
    current_state text;
BEGIN
    SELECT maker, state INTO STRICT author, current_state
      FROM payments.approval WHERE id = NEW.approval_id FOR UPDATE;
    IF NEW.actor = author THEN
        RAISE EXCEPTION 'approval maker cannot vote' USING ERRCODE = 'check_violation';
    END IF;
    IF current_state <> 'open' THEN
        RAISE EXCEPTION 'approval review is closed' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION payments.approval_vote_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'approval_vote is append-only';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER approval_vote_guard BEFORE INSERT ON payments.approval_vote
    FOR EACH ROW EXECUTE FUNCTION payments.guard_approval_vote();
CREATE TRIGGER approval_vote_no_mutation BEFORE UPDATE OR DELETE ON payments.approval_vote
    FOR EACH ROW EXECUTE FUNCTION payments.approval_vote_append_only();

ALTER TABLE payments.approval OWNER TO civiclevy_owner;
ALTER TABLE payments.approval_vote OWNER TO civiclevy_owner;
ALTER FUNCTION payments.guard_approval_vote() OWNER TO civiclevy_owner;
ALTER FUNCTION payments.approval_vote_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON payments.approval, payments.approval_vote
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
REVOKE ALL ON FUNCTION payments.guard_approval_vote(), payments.approval_vote_append_only()
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
REVOKE ALL ON SEQUENCE payments.approval_id_seq, payments.approval_vote_id_seq
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;

-- Reviews may close once, while votes are append-only.
GRANT SELECT, INSERT ON payments.approval TO civiclevy_payments_runtime;
GRANT UPDATE (state, closed_at) ON payments.approval TO civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.approval_vote TO civiclevy_payments_runtime;
GRANT USAGE, SELECT ON SEQUENCE payments.approval_id_seq, payments.approval_vote_id_seq
    TO civiclevy_payments_runtime;
GRANT EXECUTE ON FUNCTION payments.guard_approval_vote(), payments.approval_vote_append_only()
    TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.approval_vote;
DROP TABLE payments.approval;
DROP FUNCTION payments.guard_approval_vote();
DROP FUNCTION payments.approval_vote_append_only();
