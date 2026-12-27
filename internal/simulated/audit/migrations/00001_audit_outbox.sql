-- +goose Up
-- Bootstrap the cluster role safely when databases migrate concurrently.
-- +goose StatementBegin
DO $$
DECLARE
    runtime CONSTANT text := 'civiclevy_audit_runtime';
BEGIN
    FOR attempt IN 1..100 LOOP
        BEGIN
            IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = runtime) THEN
                CREATE ROLE civiclevy_audit_runtime LOGIN NOINHERIT;
                ALTER ROLE civiclevy_audit_runtime SET search_path = audit, core;
            END IF;
            IF NOT pg_has_role('civiclevy_owner', runtime, 'MEMBER') THEN
                GRANT civiclevy_audit_runtime TO civiclevy_owner;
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
    IF EXISTS (SELECT FROM pg_roles WHERE rolname = runtime AND
        (rolsuper OR rolcreatedb OR rolcreaterole OR rolinherit OR rolreplication OR rolbypassrls)) THEN
        RAISE EXCEPTION 'unsafe Audit runtime role';
    END IF;
END;
$$;
-- +goose StatementEnd

ALTER TABLE audit.goose_db_version OWNER TO civiclevy_owner;
CREATE SEQUENCE audit.outbox_sequence_seq AS integer;
CREATE TABLE audit.outbox (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id text UNIQUE NOT NULL,
    source text NOT NULL CHECK (source = 'urn:civiclevy:audit'),
    specversion text NOT NULL CHECK (specversion = '1.0'),
    event_type text NOT NULL CHECK (event_type IN
        ('io.civiclevy.audit.dispute_hold_placed', 'io.civiclevy.audit.dispute_hold_lifted')),
    event_time timestamptz NOT NULL,
    subject text NOT NULL CHECK (subject <> ''),
    revision integer NOT NULL CHECK (revision >= 0),
    sequence integer NOT NULL CHECK (sequence > 0),
    data jsonb NOT NULL,
    envelope jsonb NOT NULL,
    UNIQUE (subject, revision, sequence)
);

CREATE TABLE audit.event_delivery (
    LIKE registry.event_delivery INCLUDING ALL,
    FOREIGN KEY (event_id) REFERENCES audit.outbox(event_id)
);
CREATE TABLE audit.event_delivery_attempt (
    LIKE registry.event_delivery_attempt INCLUDING ALL,
    FOREIGN KEY (delivery_id) REFERENCES audit.event_delivery(id)
);
CREATE TABLE audit.event_dead_letter (
    LIKE registry.event_dead_letter INCLUDING ALL,
    FOREIGN KEY (delivery_id) REFERENCES audit.event_delivery(id)
);

ALTER SEQUENCE audit.outbox_sequence_seq OWNER TO civiclevy_owner;
ALTER TABLE audit.outbox OWNER TO civiclevy_owner;
ALTER TABLE audit.event_delivery OWNER TO civiclevy_owner;
ALTER TABLE audit.event_delivery_attempt OWNER TO civiclevy_owner;
ALTER TABLE audit.event_dead_letter OWNER TO civiclevy_owner;

REVOKE ALL ON SCHEMA audit FROM PUBLIC;
GRANT USAGE ON SCHEMA audit, core TO civiclevy_audit_runtime;
GRANT SELECT ON audit.goose_db_version TO civiclevy_audit_runtime;
GRANT SELECT, INSERT ON audit.outbox, audit.event_delivery_attempt TO civiclevy_audit_runtime;
GRANT SELECT, INSERT, UPDATE ON audit.event_delivery, audit.event_dead_letter TO civiclevy_audit_runtime;
GRANT USAGE ON SEQUENCE audit.outbox_sequence_seq TO civiclevy_audit_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON core.idempotency_record TO civiclevy_audit_runtime;

-- +goose Down
DROP TABLE audit.event_dead_letter, audit.event_delivery_attempt;
DROP TABLE audit.event_delivery, audit.outbox;
DROP SEQUENCE audit.outbox_sequence_seq;
