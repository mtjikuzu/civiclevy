-- +goose Up
ALTER TABLE party_application ADD COLUMN pass_reason text NOT NULL DEFAULT ''
    CHECK (pass_reason = '' OR (purpose = 'light' AND pass_reason IN ('non_resident', 'occasional_trade')));

-- A transactional counter, like tin_sequence: failed completions do not burn serials.
CREATE TABLE pass_sequence (
    id integer PRIMARY KEY CHECK (id = 1),
    next_serial bigint NOT NULL CHECK (next_serial >= 1)
);
INSERT INTO pass_sequence (id, next_serial) VALUES (1, 1);

CREATE TABLE trading_pass (
    party text PRIMARY KEY REFERENCES party(reference),
    identifier text NOT NULL UNIQUE CHECK (identifier ~ '^[A-Za-z]+[0-9]+$'),
    reason text NOT NULL CHECK (reason IN ('non_resident', 'occasional_trade')),
    starts date NOT NULL,
    ends date NOT NULL CHECK (ends > starts),
    state text NOT NULL CHECK (state IN ('live', 'expired')),
    revision integer NOT NULL CHECK (revision >= 1),
    decided_by text NOT NULL CHECK (length(decided_by) > 0),
    created_at timestamptz NOT NULL
);

-- +goose StatementBegin
CREATE FUNCTION check_pass_review() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM party p JOIN party_application a ON a.reference = p.application
        WHERE p.reference = NEW.party AND a.purpose = 'light' AND a.pass_reason = NEW.reason
          AND a.maker <> NEW.decided_by AND a.owner <> NEW.decided_by
          AND NOT EXISTS (SELECT 1 FROM party_application_contributor c
                          WHERE c.application = a.reference AND c.principal = NEW.decided_by)
    ) THEN
        RAISE EXCEPTION 'invalid pass review';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER independent_pass_review BEFORE INSERT OR UPDATE OF decided_by, party ON trading_pass
    FOR EACH ROW EXECUTE FUNCTION check_pass_review();

-- +goose Down
DROP TABLE trading_pass;
DROP FUNCTION check_pass_review();
DROP TABLE pass_sequence;
ALTER TABLE party_application DROP COLUMN pass_reason;
