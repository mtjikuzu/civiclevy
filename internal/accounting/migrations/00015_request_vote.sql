-- +goose Up
ALTER TABLE accounting.request DROP CONSTRAINT request_state_check,
    ADD CONSTRAINT request_state_check CHECK (state IN (
        'draft', 'pending_approval', 'sent_back', 'approved', 'completed', 'rejected', 'cancelled'));
GRANT UPDATE (pinned_schedule) ON accounting.request TO civiclevy_accounting_runtime;

CREATE TABLE accounting.request_vote (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    request_id bigint NOT NULL REFERENCES accounting.request(id),
    level text NOT NULL CHECK (btrim(level) <> ''),
    actor text NOT NULL CHECK (btrim(actor) <> ''),
    decision text NOT NULL CHECK (decision IN ('approve', 'send_back', 'reject')),
    reason text NOT NULL DEFAULT '',
    CHECK (decision = 'approve' OR reason ~ '[^[:space:]]'),
    UNIQUE (request_id, actor)
);

-- +goose StatementBegin
CREATE FUNCTION accounting.guard_request_vote() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    author text;
    current_state text;
BEGIN
    SELECT maker, state INTO STRICT author, current_state
      FROM accounting.request WHERE id = NEW.request_id FOR UPDATE;
    IF NEW.actor = author THEN
        RAISE EXCEPTION 'request maker cannot vote' USING ERRCODE = 'check_violation';
    END IF;
    IF current_state <> 'pending_approval' THEN
        RAISE EXCEPTION 'request is not pending approval' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER request_vote_guard BEFORE INSERT ON accounting.request_vote
    FOR EACH ROW EXECUTE FUNCTION accounting.guard_request_vote();
CREATE TRIGGER request_vote_append_only BEFORE UPDATE OR DELETE ON accounting.request_vote
    FOR EACH ROW EXECUTE FUNCTION accounting.reject_journal_mutation();

ALTER TABLE accounting.request_vote OWNER TO civiclevy_owner;
ALTER FUNCTION accounting.guard_request_vote() OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.request_vote FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
REVOKE ALL ON FUNCTION accounting.guard_request_vote() FROM PUBLIC, civiclevy_runtime;
GRANT SELECT, INSERT ON accounting.request_vote TO civiclevy_accounting_runtime;
GRANT EXECUTE ON FUNCTION accounting.guard_request_vote() TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.request_vote;
DROP FUNCTION accounting.guard_request_vote();
REVOKE UPDATE (pinned_schedule) ON accounting.request FROM civiclevy_accounting_runtime;
ALTER TABLE accounting.request DROP CONSTRAINT request_state_check,
    ADD CONSTRAINT request_state_check CHECK (state IN ('draft', 'pending_approval', 'cancelled'));
