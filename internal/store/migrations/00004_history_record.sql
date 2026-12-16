-- +goose Up
CREATE TABLE history_record (
    id                    bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    target                text        NOT NULL,
    target_revision       integer,
    action                text        NOT NULL,
    actor                 text        NOT NULL,
    office                text        NOT NULL,
    recorded_at           timestamptz NOT NULL,
    outcome               text        NOT NULL,
    previous_state        text        NOT NULL DEFAULT '',
    next_state            text        NOT NULL DEFAULT '',
    changed_fields        text[]      NOT NULL DEFAULT '{}',
    reason                text        NOT NULL DEFAULT '',
    purpose               text        NOT NULL DEFAULT '',
    basis_reference       text        NOT NULL DEFAULT '',
    channel               text        NOT NULL,
    correlation_reference text        NOT NULL
);

-- +goose StatementBegin
CREATE FUNCTION reject_history_record_mutation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'history_record is append-only';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER history_record_no_mutation
    BEFORE UPDATE OR DELETE ON history_record
    FOR EACH ROW
    EXECUTE FUNCTION reject_history_record_mutation();

-- +goose Down
DROP TRIGGER IF EXISTS history_record_no_mutation ON history_record;
DROP FUNCTION IF EXISTS reject_history_record_mutation();
DROP TABLE history_record;
