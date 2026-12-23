-- +goose Up
-- Serialize the simulated receiver and publishers before allocating positions.
CREATE TABLE customs_hold_receiver (
    singleton boolean PRIMARY KEY CHECK (singleton),
    available boolean NOT NULL
);
INSERT INTO customs_hold_receiver VALUES (true, true);

CREATE TABLE customs_hold (
    position bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    target text NOT NULL,
    revision integer NOT NULL,
    action text NOT NULL,
    taxpayer text NOT NULL REFERENCES taxpayer(reference),
    pack_version text NOT NULL,
    queued_at timestamptz NOT NULL,
    deadline timestamptz NOT NULL CHECK (deadline > queued_at),
    missed_deadline boolean NOT NULL DEFAULT false,
    delivered_at timestamptz,
    UNIQUE (target, revision, action)
);
CREATE INDEX customs_hold_pending ON customs_hold(position) WHERE delivered_at IS NULL;

CREATE TABLE customs_hold_receipt (
    receipt_order bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
    position bigint PRIMARY KEY REFERENCES customs_hold(position),
    trader_id text NOT NULL,
    instruction text NOT NULL CHECK (instruction = 'hold_new_declarations'),
    received_at timestamptz NOT NULL,
    elapsed_ms bigint NOT NULL CHECK (elapsed_ms >= 0)
);
CREATE TRIGGER protect_customs_hold BEFORE UPDATE OR DELETE ON customs_hold_receipt
    FOR EACH ROW EXECUTE FUNCTION reject_history_record_mutation();

-- +goose Down
DROP TABLE customs_hold_receipt, customs_hold, customs_hold_receiver;
