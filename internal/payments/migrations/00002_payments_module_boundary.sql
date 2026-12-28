-- +goose Up
-- The simulation's migration created schema payments and its runtime role.
-- The module owns that schema from here on: its objects belong to the owner,
-- the runtime role reaches only its own schema and the core tables shared with
-- the other modules, and no other module runtime role reaches payments.
ALTER SCHEMA payments OWNER TO civiclevy_owner;
ALTER TABLE payments.goose_db_version OWNER TO civiclevy_owner;
ALTER SEQUENCE payments.goose_db_version_id_seq OWNER TO civiclevy_owner;

REVOKE ALL ON SCHEMA payments FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
REVOKE ALL ON ALL TABLES IN SCHEMA payments FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA payments FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
REVOKE ALL ON ALL ROUTINES IN SCHEMA payments FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;

-- The payments role reaches no other module schema or the public schema. Core
-- objects are revoked here so core_access.txt grants the same narrow set that
-- Filing and Accounting hold.
REVOKE ALL ON SCHEMA registry FROM civiclevy_payments_runtime;
REVOKE ALL ON ALL TABLES IN SCHEMA registry FROM civiclevy_payments_runtime;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA registry FROM civiclevy_payments_runtime;
REVOKE ALL ON ALL ROUTINES IN SCHEMA registry FROM civiclevy_payments_runtime;

REVOKE ALL ON SCHEMA core FROM civiclevy_payments_runtime;
REVOKE ALL ON ALL TABLES IN SCHEMA core FROM civiclevy_payments_runtime;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA core FROM civiclevy_payments_runtime;
REVOKE ALL ON ALL ROUTINES IN SCHEMA core FROM civiclevy_payments_runtime;

REVOKE ALL ON SCHEMA public FROM civiclevy_payments_runtime;
REVOKE ALL ON ALL TABLES IN SCHEMA public FROM civiclevy_payments_runtime;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM civiclevy_payments_runtime;
REVOKE ALL ON ALL ROUTINES IN SCHEMA public FROM civiclevy_payments_runtime;

-- Other module schemas and roles may not exist when payments migrations run
-- in isolation, so each is touched only when this database or cluster has it.
-- +goose StatementBegin
DO $$
DECLARE
    other_role text;
BEGIN
    IF EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'filing') THEN
        EXECUTE 'REVOKE ALL ON SCHEMA filing FROM civiclevy_payments_runtime';
        EXECUTE 'REVOKE ALL ON ALL TABLES IN SCHEMA filing FROM civiclevy_payments_runtime';
        EXECUTE 'REVOKE ALL ON ALL SEQUENCES IN SCHEMA filing FROM civiclevy_payments_runtime';
        EXECUTE 'REVOKE ALL ON ALL ROUTINES IN SCHEMA filing FROM civiclevy_payments_runtime';
    END IF;
    IF EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'accounting') THEN
        EXECUTE 'REVOKE ALL ON SCHEMA accounting FROM civiclevy_payments_runtime';
        EXECUTE 'REVOKE ALL ON ALL TABLES IN SCHEMA accounting FROM civiclevy_payments_runtime';
        EXECUTE 'REVOKE ALL ON ALL SEQUENCES IN SCHEMA accounting FROM civiclevy_payments_runtime';
        EXECUTE 'REVOKE ALL ON ALL ROUTINES IN SCHEMA accounting FROM civiclevy_payments_runtime';
    END IF;
    IF EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'enforcement') THEN
        EXECUTE 'REVOKE ALL ON SCHEMA enforcement FROM civiclevy_payments_runtime';
        EXECUTE 'REVOKE ALL ON ALL TABLES IN SCHEMA enforcement FROM civiclevy_payments_runtime';
        EXECUTE 'REVOKE ALL ON ALL SEQUENCES IN SCHEMA enforcement FROM civiclevy_payments_runtime';
        EXECUTE 'REVOKE ALL ON ALL ROUTINES IN SCHEMA enforcement FROM civiclevy_payments_runtime';
    END IF;
    IF EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'audit') THEN
        EXECUTE 'REVOKE ALL ON SCHEMA audit FROM civiclevy_payments_runtime';
        EXECUTE 'REVOKE ALL ON ALL TABLES IN SCHEMA audit FROM civiclevy_payments_runtime';
        EXECUTE 'REVOKE ALL ON ALL SEQUENCES IN SCHEMA audit FROM civiclevy_payments_runtime';
        EXECUTE 'REVOKE ALL ON ALL ROUTINES IN SCHEMA audit FROM civiclevy_payments_runtime';
    END IF;

    FOREACH other_role IN ARRAY ARRAY[
        'civiclevy_accounting_runtime', 'civiclevy_filing_runtime',
        'civiclevy_enforcement_runtime', 'civiclevy_audit_runtime'
    ] LOOP
        IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = other_role) THEN
            EXECUTE format('REVOKE ALL ON SCHEMA payments FROM %I', other_role);
            EXECUTE format('REVOKE ALL ON ALL TABLES IN SCHEMA payments FROM %I', other_role);
            EXECUTE format('REVOKE ALL ON ALL SEQUENCES IN SCHEMA payments FROM %I', other_role);
            EXECUTE format('REVOKE ALL ON ALL ROUTINES IN SCHEMA payments FROM %I', other_role);
        END IF;
    END LOOP;
END;
$$;
-- +goose StatementEnd

GRANT USAGE ON SCHEMA payments TO civiclevy_payments_runtime;
GRANT SELECT ON payments.goose_db_version TO civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.outbox, payments.event_delivery_attempt TO civiclevy_payments_runtime;
GRANT SELECT, INSERT, UPDATE ON payments.event_delivery, payments.event_dead_letter TO civiclevy_payments_runtime;
GRANT USAGE ON SEQUENCE payments.outbox_sequence_seq TO civiclevy_payments_runtime;
GRANT EXECUTE ON ALL ROUTINES IN SCHEMA payments TO civiclevy_payments_runtime;

-- Migration history stays read-only to the runtime role.
REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON payments.goose_db_version FROM civiclevy_payments_runtime;
REVOKE ALL ON SEQUENCE payments.goose_db_version_id_seq FROM civiclevy_payments_runtime;

-- Objects created later by owner in payments follow the same boundary.
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA payments REVOKE ALL ON TABLES FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA payments REVOKE ALL ON SEQUENCES FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA payments REVOKE ALL ON FUNCTIONS FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA payments REVOKE ALL ON TYPES FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA payments GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO civiclevy_payments_runtime;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA payments GRANT USAGE ON SEQUENCES TO civiclevy_payments_runtime;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA payments GRANT EXECUTE ON FUNCTIONS TO civiclevy_payments_runtime;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA payments GRANT USAGE ON TYPES TO civiclevy_payments_runtime;

-- +goose Down
-- Bindings and roles are shared by every database in the cluster; rolling
-- them back would break sibling databases, so rollback is a forward migration.
SELECT 1;
