-- +goose Up
-- Shared maker-checker decision records: votes, contributors and the extension
-- fact written when an extension request is approved. Votes and contributors
-- are append-only, and a vote from a request's proposer or contributor is
-- refused by the database as well as the service.
CREATE TABLE filing.request_vote (
    id          bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    request     text        NOT NULL REFERENCES filing.request(reference),
    level       integer     NOT NULL CHECK (level >= 1),
    voter       text        NOT NULL CHECK (length(voter) > 0),
    decision    text        NOT NULL CHECK (decision IN ('approve', 'reject', 'send_back')),
    reason      text        NOT NULL DEFAULT '',
    recorded_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT request_vote_request_voter_key UNIQUE (request, voter)
);
ALTER TABLE filing.request_vote OWNER TO civiclevy_owner;
ALTER SEQUENCE filing.request_vote_id_seq OWNER TO civiclevy_owner;

REVOKE ALL ON filing.request_vote FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
REVOKE ALL ON SEQUENCE filing.request_vote_id_seq FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.request_vote TO civiclevy_filing_runtime;
GRANT USAGE, SELECT ON SEQUENCE filing.request_vote_id_seq TO civiclevy_filing_runtime;

CREATE TABLE filing.request_contributor (
    request     text NOT NULL REFERENCES filing.request(reference),
    principal   text NOT NULL CHECK (length(principal) > 0),
    PRIMARY KEY (request, principal)
);
ALTER TABLE filing.request_contributor OWNER TO civiclevy_owner;

REVOKE ALL ON filing.request_contributor FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.request_contributor TO civiclevy_filing_runtime;

CREATE TABLE filing.obligation_extension (
    request           text        PRIMARY KEY REFERENCES filing.request(reference),
    obligation        text        NOT NULL REFERENCES filing.obligation(reference),
    previous_due_date text        NOT NULL CHECK (length(previous_due_date) > 0),
    new_due_date      text        NOT NULL CHECK (length(new_due_date) > 0),
    recorded_at       timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE filing.obligation_extension OWNER TO civiclevy_owner;

CREATE INDEX obligation_extension_obligation_idx
    ON filing.obligation_extension (obligation);

REVOKE ALL ON filing.obligation_extension FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.obligation_extension TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE FUNCTION filing.request_vote_separation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    proposed text;
BEGIN
    SELECT proposed_by INTO proposed
    FROM filing.request WHERE reference = NEW.request;
    IF proposed IS NOT NULL AND (
        NEW.voter = proposed OR EXISTS (
            SELECT 1 FROM filing.request_contributor
            WHERE request = NEW.request AND principal = NEW.voter
        )
    ) THEN
        RAISE EXCEPTION 'separation of duties: voter may not decide a request they proposed or contributed to'
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.request_vote_separation() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.request_vote_separation() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER request_vote_separation_check
    BEFORE INSERT ON filing.request_vote
    FOR EACH ROW EXECUTE FUNCTION filing.request_vote_separation();

-- +goose StatementBegin
CREATE FUNCTION filing.request_vote_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'request_vote is append-only';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.request_vote_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.request_vote_append_only() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER request_vote_no_mutation
    BEFORE UPDATE OR DELETE ON filing.request_vote
    FOR EACH ROW EXECUTE FUNCTION filing.request_vote_append_only();

-- +goose StatementBegin
CREATE FUNCTION filing.request_contributor_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'request_contributor is append-only';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.request_contributor_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.request_contributor_append_only() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER request_contributor_no_mutation
    BEFORE UPDATE OR DELETE ON filing.request_contributor
    FOR EACH ROW EXECUTE FUNCTION filing.request_contributor_append_only();

-- +goose StatementBegin
CREATE FUNCTION filing.obligation_extension_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'obligation_extension is append-only';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.obligation_extension_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.obligation_extension_append_only() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER obligation_extension_no_mutation
    BEFORE UPDATE OR DELETE ON filing.obligation_extension
    FOR EACH ROW EXECUTE FUNCTION filing.obligation_extension_append_only();

-- +goose Down
DROP TRIGGER obligation_extension_no_mutation ON filing.obligation_extension;
DROP FUNCTION filing.obligation_extension_append_only();
DROP TRIGGER request_contributor_no_mutation ON filing.request_contributor;
DROP FUNCTION filing.request_contributor_append_only();
DROP TRIGGER request_vote_no_mutation ON filing.request_vote;
DROP FUNCTION filing.request_vote_append_only();
DROP TRIGGER request_vote_separation_check ON filing.request_vote;
DROP FUNCTION filing.request_vote_separation();
DROP INDEX filing.obligation_extension_obligation_idx;
DROP TABLE filing.obligation_extension;
DROP TABLE filing.request_contributor;
DROP TABLE filing.request_vote;
