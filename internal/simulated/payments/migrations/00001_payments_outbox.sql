-- +goose Up
-- The runtime role is shared across databases. A concurrent bootstrap may
-- commit the same role and membership while this transaction is waiting.
-- +goose StatementBegin
DO $$
DECLARE
    runtime_role CONSTANT text := 'civiclevy_payments_runtime';
BEGIN
    FOR attempt IN 1..100 LOOP
        BEGIN
            IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = runtime_role) THEN
                CREATE ROLE civiclevy_payments_runtime LOGIN NOINHERIT;
                ALTER ROLE civiclevy_payments_runtime SET search_path = payments, core;
            END IF;
            IF NOT pg_has_role('civiclevy_owner', runtime_role, 'MEMBER') THEN
                GRANT civiclevy_payments_runtime TO civiclevy_owner;
            END IF;
            EXIT;
        EXCEPTION WHEN unique_violation OR duplicate_object OR serialization_failure
                       OR deadlock_detected OR SQLSTATE 'XX000' THEN
            IF attempt = 100 THEN
                RAISE;
            END IF;
            PERFORM pg_sleep(0.01);
        END;
    END LOOP;
    IF EXISTS (SELECT FROM pg_roles WHERE rolname = runtime_role
               AND (rolsuper OR rolcreatedb OR rolcreaterole OR rolinherit OR rolreplication OR rolbypassrls)) THEN
        RAISE EXCEPTION 'unsafe Payments runtime role';
    END IF;
END;
$$;
-- +goose StatementEnd

ALTER TABLE payments.goose_db_version OWNER TO civiclevy_owner;
CREATE SEQUENCE payments.outbox_sequence_seq AS integer;
CREATE TABLE payments.outbox (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id text UNIQUE NOT NULL,
    specversion text NOT NULL CHECK (specversion = '1.0'),
    event_type text NOT NULL,
    source text NOT NULL CHECK (source = 'urn:civiclevy:payments'),
    subject text NOT NULL CHECK (subject <> ''),
    revision integer NOT NULL CHECK (revision >= 0),
    sequence integer NOT NULL CHECK (sequence > 0),
    event_time timestamptz NOT NULL,
    data jsonb NOT NULL,
    envelope jsonb NOT NULL,
    UNIQUE (subject, revision, sequence)
);

-- Copy the dispatcher's table definitions, constraints and indexes once.
-- LIKE creates independent identities and leaves foreign keys to this schema.
CREATE TABLE payments.event_delivery (
    LIKE registry.event_delivery INCLUDING ALL,
    FOREIGN KEY (event_id) REFERENCES payments.outbox(event_id)
);
CREATE TABLE payments.event_delivery_attempt (
    LIKE registry.event_delivery_attempt INCLUDING ALL,
    FOREIGN KEY (delivery_id) REFERENCES payments.event_delivery(id)
);
CREATE TABLE payments.event_dead_letter (
    LIKE registry.event_dead_letter INCLUDING ALL,
    FOREIGN KEY (delivery_id) REFERENCES payments.event_delivery(id)
);

ALTER SEQUENCE payments.outbox_sequence_seq OWNER TO civiclevy_owner;
ALTER TABLE payments.outbox OWNER TO civiclevy_owner;
ALTER TABLE payments.event_delivery OWNER TO civiclevy_owner;
ALTER TABLE payments.event_delivery_attempt OWNER TO civiclevy_owner;
ALTER TABLE payments.event_dead_letter OWNER TO civiclevy_owner;

REVOKE ALL ON SCHEMA payments FROM PUBLIC;
GRANT USAGE ON SCHEMA payments, core TO civiclevy_payments_runtime;
GRANT SELECT ON payments.goose_db_version TO civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.outbox, payments.event_delivery_attempt TO civiclevy_payments_runtime;
GRANT SELECT, INSERT, UPDATE ON payments.event_delivery, payments.event_dead_letter TO civiclevy_payments_runtime;
GRANT USAGE ON SEQUENCE payments.outbox_sequence_seq TO civiclevy_payments_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON core.idempotency_record TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.event_dead_letter, payments.event_delivery_attempt;
DROP TABLE payments.event_delivery, payments.outbox;
DROP SEQUENCE payments.outbox_sequence_seq;
