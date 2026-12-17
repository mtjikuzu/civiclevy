-- +goose Up
CREATE TABLE pass_revocation_request (
    identifier text PRIMARY KEY REFERENCES trading_pass(identifier),
    target_revision integer NOT NULL CHECK (target_revision > 0),
    maker text NOT NULL CHECK (length(maker) > 0),
    reason text NOT NULL CHECK (length(btrim(reason)) > 0),
    requested_at timestamptz NOT NULL,
    UNIQUE (identifier, target_revision, maker)
);
CREATE TABLE pass_revocation (
    identifier text PRIMARY KEY,
    target_revision integer NOT NULL,
    maker text NOT NULL,
    checker text NOT NULL CHECK (length(checker) > 0 AND checker <> maker),
    reason text NOT NULL CHECK (length(btrim(reason)) > 0),
    revoked_at timestamptz NOT NULL,
    FOREIGN KEY (identifier, target_revision, maker)
        REFERENCES pass_revocation_request(identifier, target_revision, maker)
);
CREATE TRIGGER immutable_pass_request BEFORE UPDATE OR DELETE ON pass_revocation_request
    FOR EACH ROW EXECUTE FUNCTION reject_history_record_mutation();
CREATE TRIGGER immutable_pass_revocation BEFORE UPDATE OR DELETE ON pass_revocation
    FOR EACH ROW EXECUTE FUNCTION reject_history_record_mutation();

ALTER TABLE trading_pass DROP CONSTRAINT trading_pass_state_check;
ALTER TABLE trading_pass ADD CONSTRAINT trading_pass_state_check
    CHECK (state IN ('live', 'expired', 'revoked', 'converted'));
CREATE INDEX trading_pass_due ON trading_pass(ends) WHERE state = 'live';

-- +goose Down
DROP INDEX trading_pass_due;
ALTER TABLE trading_pass DROP CONSTRAINT trading_pass_state_check;
ALTER TABLE trading_pass ADD CONSTRAINT trading_pass_state_check CHECK (state IN ('live', 'expired'));
DROP TABLE pass_revocation;
DROP TABLE pass_revocation_request;
