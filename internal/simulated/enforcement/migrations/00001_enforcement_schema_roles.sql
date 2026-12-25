-- +goose Up
-- The simulated Enforcement receiver owns schema enforcement, its migration
-- history and a least-privileged runtime role, using the same boundary as the
-- registry, Filing and accounting schemas. Roles are cluster-wide while tests
-- create databases in parallel, so shared catalog writes are retried on transient
-- concurrent-update errors.
-- +goose StatementBegin
DO $$
DECLARE
    role_name text := 'civiclevy_enforcement_runtime';
    attempt integer;
    needs_change boolean;
BEGIN
    FOR attempt IN 1..100 LOOP
        EXIT WHEN EXISTS (SELECT 1 FROM pg_roles WHERE rolname = role_name);
        BEGIN
            EXECUTE format(
                'CREATE ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION',
                role_name);
            EXIT;
        EXCEPTION
            WHEN unique_violation OR duplicate_object OR SQLSTATE 'XX000'
                 OR SQLSTATE '40001' OR SQLSTATE '40P01' THEN
                PERFORM pg_sleep(0.01);
        END;
    END LOOP;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = role_name) THEN
        RAISE EXCEPTION '% role could not be created', role_name;
    END IF;

    FOR attempt IN 1..100 LOOP
        SELECT NOT (rolcanlogin AND NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole
                    AND NOT rolinherit AND NOT rolreplication)
          INTO needs_change
          FROM pg_roles WHERE rolname = role_name;
        EXIT WHEN NOT coalesce(needs_change, true);
        BEGIN
            EXECUTE format(
                'ALTER ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION',
                role_name);
            EXIT;
        EXCEPTION
            WHEN SQLSTATE 'XX000' OR SQLSTATE '40001' OR SQLSTATE '40P01' THEN
                PERFORM pg_sleep(0.01);
        END;
    END LOOP;

    FOR attempt IN 1..100 LOOP
        SELECT NOT EXISTS (
            SELECT 1 FROM pg_db_role_setting s JOIN pg_roles r ON r.oid = s.setrole
            WHERE s.setdatabase = 0 AND r.rolname = role_name
              AND 'search_path=enforcement' = ANY (s.setconfig)
        ) INTO needs_change;
        EXIT WHEN NOT coalesce(needs_change, true);
        BEGIN
            EXECUTE format('ALTER ROLE %I SET search_path = enforcement', role_name);
            EXIT;
        EXCEPTION
            WHEN SQLSTATE 'XX000' OR SQLSTATE '40001' OR SQLSTATE '40P01' THEN
                PERFORM pg_sleep(0.01);
        END;
    END LOOP;

    -- The owner may run the service pool under SET ROLE enforcement runtime,
    -- while the runtime role is never a member of the owner role.
    FOR attempt IN 1..100 LOOP
        SELECT NOT EXISTS (
            SELECT 1 FROM pg_auth_members m
            JOIN pg_roles granted ON granted.oid = m.roleid
            JOIN pg_roles member ON member.oid = m.member
            WHERE granted.rolname = role_name AND member.rolname = 'civiclevy_owner'
        ) INTO needs_change;
        EXIT WHEN NOT coalesce(needs_change, true);
        BEGIN
            EXECUTE format('GRANT %I TO civiclevy_owner', role_name);
            EXIT;
        EXCEPTION
            WHEN unique_violation OR duplicate_object OR SQLSTATE 'XX000'
                 OR SQLSTATE '40001' OR SQLSTATE '40P01' THEN
                PERFORM pg_sleep(0.01);
        END;
    END LOOP;

    IF (SELECT count(*) FROM pg_roles
        WHERE rolname = role_name
          AND rolcanlogin AND NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole
          AND NOT rolinherit AND NOT rolreplication) <> 1 THEN
        RAISE EXCEPTION 'enforcement runtime role attributes did not converge';
    END IF;
    IF (SELECT count(*) FROM pg_db_role_setting s JOIN pg_roles r ON r.oid = s.setrole
        WHERE s.setdatabase = 0 AND r.rolname = role_name
          AND 'search_path=enforcement' = ANY (s.setconfig)) <> 1 THEN
        RAISE EXCEPTION 'enforcement runtime role search_path did not converge';
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_auth_members m
        JOIN pg_roles granted ON granted.oid = m.roleid
        JOIN pg_roles member ON member.oid = m.member
        WHERE granted.rolname = role_name AND member.rolname = 'civiclevy_owner') THEN
        RAISE EXCEPTION 'enforcement runtime membership did not converge';
    END IF;
END;
$$;
-- +goose StatementEnd

CREATE SCHEMA IF NOT EXISTS enforcement AUTHORIZATION civiclevy_owner;
ALTER SCHEMA enforcement OWNER TO civiclevy_owner;

-- Goose created its version table in enforcement before this migration ran, as
-- the bootstrap connection role. Transfer it and its sequence to owner.
ALTER TABLE enforcement.goose_db_version OWNER TO civiclevy_owner;
ALTER SEQUENCE enforcement.goose_db_version_id_seq OWNER TO civiclevy_owner;

-- The enforcement role reaches only its own schema; the module runtime roles
-- cannot reach each other's schemas.
REVOKE ALL ON SCHEMA enforcement FROM PUBLIC, civiclevy_runtime, civiclevy_enforcement_runtime;
REVOKE ALL ON ALL TABLES IN SCHEMA enforcement FROM PUBLIC, civiclevy_runtime, civiclevy_enforcement_runtime;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA enforcement FROM PUBLIC, civiclevy_runtime, civiclevy_enforcement_runtime;
REVOKE ALL ON ALL ROUTINES IN SCHEMA enforcement FROM PUBLIC, civiclevy_runtime, civiclevy_enforcement_runtime;

REVOKE ALL ON SCHEMA registry FROM civiclevy_enforcement_runtime;
REVOKE ALL ON ALL TABLES IN SCHEMA registry FROM civiclevy_enforcement_runtime;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA registry FROM civiclevy_enforcement_runtime;
REVOKE ALL ON ALL ROUTINES IN SCHEMA registry FROM civiclevy_enforcement_runtime;

REVOKE ALL ON SCHEMA core FROM civiclevy_enforcement_runtime;
REVOKE ALL ON ALL TABLES IN SCHEMA core FROM civiclevy_enforcement_runtime;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA core FROM civiclevy_enforcement_runtime;
REVOKE ALL ON ALL ROUTINES IN SCHEMA core FROM civiclevy_enforcement_runtime;

REVOKE ALL ON SCHEMA public FROM civiclevy_enforcement_runtime;
REVOKE ALL ON ALL TABLES IN SCHEMA public FROM civiclevy_enforcement_runtime;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM civiclevy_enforcement_runtime;
REVOKE ALL ON ALL ROUTINES IN SCHEMA public FROM civiclevy_enforcement_runtime;

-- Filing and accounting may not be present when enforcement migrations run
-- in isolation, so their schemas and roles are touched only when this
-- database has them.
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'filing') THEN
        EXECUTE 'REVOKE ALL ON SCHEMA filing FROM civiclevy_enforcement_runtime';
        EXECUTE 'REVOKE ALL ON ALL TABLES IN SCHEMA filing FROM civiclevy_enforcement_runtime';
        EXECUTE 'REVOKE ALL ON ALL SEQUENCES IN SCHEMA filing FROM civiclevy_enforcement_runtime';
        EXECUTE 'REVOKE ALL ON ALL ROUTINES IN SCHEMA filing FROM civiclevy_enforcement_runtime';
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'civiclevy_filing_runtime') THEN
        EXECUTE 'REVOKE ALL ON SCHEMA enforcement FROM civiclevy_filing_runtime';
        EXECUTE 'REVOKE ALL ON ALL TABLES IN SCHEMA enforcement FROM civiclevy_filing_runtime';
        EXECUTE 'REVOKE ALL ON ALL SEQUENCES IN SCHEMA enforcement FROM civiclevy_filing_runtime';
        EXECUTE 'REVOKE ALL ON ALL ROUTINES IN SCHEMA enforcement FROM civiclevy_filing_runtime';
    END IF;
    IF EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'accounting') THEN
        EXECUTE 'REVOKE ALL ON SCHEMA accounting FROM civiclevy_enforcement_runtime';
        EXECUTE 'REVOKE ALL ON ALL TABLES IN SCHEMA accounting FROM civiclevy_enforcement_runtime';
        EXECUTE 'REVOKE ALL ON ALL SEQUENCES IN SCHEMA accounting FROM civiclevy_enforcement_runtime';
        EXECUTE 'REVOKE ALL ON ALL ROUTINES IN SCHEMA accounting FROM civiclevy_enforcement_runtime';
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'civiclevy_accounting_runtime') THEN
        EXECUTE 'REVOKE ALL ON SCHEMA enforcement FROM civiclevy_accounting_runtime';
        EXECUTE 'REVOKE ALL ON ALL TABLES IN SCHEMA enforcement FROM civiclevy_accounting_runtime';
        EXECUTE 'REVOKE ALL ON ALL SEQUENCES IN SCHEMA enforcement FROM civiclevy_accounting_runtime';
        EXECUTE 'REVOKE ALL ON ALL ROUTINES IN SCHEMA enforcement FROM civiclevy_accounting_runtime';
    END IF;
END;
$$;
-- +goose StatementEnd

GRANT USAGE ON SCHEMA enforcement TO civiclevy_enforcement_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA enforcement TO civiclevy_enforcement_runtime;
GRANT USAGE ON ALL SEQUENCES IN SCHEMA enforcement TO civiclevy_enforcement_runtime;
GRANT EXECUTE ON ALL ROUTINES IN SCHEMA enforcement TO civiclevy_enforcement_runtime;

-- Migration history stays read-only to the runtime role.
REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON enforcement.goose_db_version FROM civiclevy_enforcement_runtime;
REVOKE ALL ON SEQUENCE enforcement.goose_db_version_id_seq FROM civiclevy_enforcement_runtime;

-- Objects created later by owner in enforcement follow the same boundary.
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA enforcement REVOKE ALL ON TABLES FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA enforcement REVOKE ALL ON SEQUENCES FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA enforcement REVOKE ALL ON FUNCTIONS FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA enforcement REVOKE ALL ON TYPES FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA enforcement GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO civiclevy_enforcement_runtime;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA enforcement GRANT USAGE ON SEQUENCES TO civiclevy_enforcement_runtime;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA enforcement GRANT EXECUTE ON FUNCTIONS TO civiclevy_enforcement_runtime;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA enforcement GRANT USAGE ON TYPES TO civiclevy_enforcement_runtime;

-- +goose Down
-- Bindings and roles are shared by every database in the cluster; rolling
-- them back would break sibling databases, so rollback is a forward migration.
SELECT 1;
