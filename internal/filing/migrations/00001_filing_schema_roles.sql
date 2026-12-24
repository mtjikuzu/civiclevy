-- +goose Up
-- Filing owns schema filing, its migration history table, its objects and a
-- dedicated runtime role. The registry owner role owns the schema and objects
-- and runs DDL; the Filing runtime role is the least-privileged session the
-- Filing service pool switches to.
--
-- Roles are cluster-wide while every test creates its own database, so two
-- migrations can race to create or alter the same role. Shared-catalog writes
-- are conditional and retried on transient concurrent-update errors; a retry
-- re-reads the catalog so the committed winner supplies the desired state.
-- +goose StatementBegin
DO $$
DECLARE
    role_name text := 'civiclevy_filing_runtime';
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
              AND 'search_path=filing' = ANY (s.setconfig)
        ) INTO needs_change;
        EXIT WHEN NOT coalesce(needs_change, true);
        BEGIN
            EXECUTE format('ALTER ROLE %I SET search_path = filing', role_name);
            EXIT;
        EXCEPTION
            WHEN SQLSTATE 'XX000' OR SQLSTATE '40001' OR SQLSTATE '40P01' THEN
                PERFORM pg_sleep(0.01);
        END;
    END LOOP;

    -- The owner may run the service pool under SET ROLE filing runtime, but
    -- the Filing runtime role is never a member of the owner role.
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
        RAISE EXCEPTION 'filing runtime role attributes did not converge';
    END IF;
    IF (SELECT count(*) FROM pg_db_role_setting s JOIN pg_roles r ON r.oid = s.setrole
        WHERE s.setdatabase = 0 AND r.rolname = role_name
          AND 'search_path=filing' = ANY (s.setconfig)) <> 1 THEN
        RAISE EXCEPTION 'filing runtime role search_path did not converge';
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_auth_members m
        JOIN pg_roles granted ON granted.oid = m.roleid
        JOIN pg_roles member ON member.oid = m.member
        WHERE granted.rolname = role_name AND member.rolname = 'civiclevy_owner') THEN
        RAISE EXCEPTION 'filing runtime membership did not converge';
    END IF;
END;
$$;
-- +goose StatementEnd

CREATE SCHEMA IF NOT EXISTS filing AUTHORIZATION civiclevy_owner;
ALTER SCHEMA filing OWNER TO civiclevy_owner;

-- Goose created its version table in filing before this migration ran, as the
-- bootstrap connection role. Transfer it and its identity sequence to owner.
ALTER TABLE filing.goose_db_version OWNER TO civiclevy_owner;
ALTER SEQUENCE filing.goose_db_version_id_seq OWNER TO civiclevy_owner;

-- One marker table used only by the schema and role tests in F0c.
CREATE TABLE filing.marker (
    id bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    note text NOT NULL
);
ALTER TABLE filing.marker OWNER TO civiclevy_owner;
ALTER SEQUENCE filing.marker_id_seq OWNER TO civiclevy_owner;

-- Nothing in public or registry is reachable by the Filing runtime role, and
-- neither runtime role may reach Filing. The registry owner still owns and
-- manages registry through its own role.
REVOKE ALL ON SCHEMA filing FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
REVOKE ALL ON ALL TABLES IN SCHEMA filing FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA filing FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
REVOKE ALL ON ALL ROUTINES IN SCHEMA filing FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

REVOKE ALL ON SCHEMA registry FROM civiclevy_filing_runtime;
REVOKE ALL ON ALL TABLES IN SCHEMA registry FROM civiclevy_filing_runtime;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA registry FROM civiclevy_filing_runtime;
REVOKE ALL ON ALL ROUTINES IN SCHEMA registry FROM civiclevy_filing_runtime;

REVOKE ALL ON SCHEMA public FROM civiclevy_filing_runtime;
REVOKE ALL ON ALL TABLES IN SCHEMA public FROM civiclevy_filing_runtime;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM civiclevy_filing_runtime;
REVOKE ALL ON ALL ROUTINES IN SCHEMA public FROM civiclevy_filing_runtime;

GRANT USAGE ON SCHEMA filing TO civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA filing TO civiclevy_filing_runtime;
GRANT USAGE ON ALL SEQUENCES IN SCHEMA filing TO civiclevy_filing_runtime;
GRANT EXECUTE ON ALL ROUTINES IN SCHEMA filing TO civiclevy_filing_runtime;

-- The migration history is read-only to the runtime role. The service only
-- reads it for readiness; owner runs DDL and migrations.
REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON filing.goose_db_version FROM civiclevy_filing_runtime;
REVOKE ALL ON SEQUENCE filing.goose_db_version_id_seq FROM civiclevy_filing_runtime;

-- Objects created later by owner in filing follow the same boundary.
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA filing REVOKE ALL ON TABLES FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA filing REVOKE ALL ON SEQUENCES FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA filing REVOKE ALL ON FUNCTIONS FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA filing REVOKE ALL ON TYPES FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA filing GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO civiclevy_filing_runtime;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA filing GRANT USAGE ON SEQUENCES TO civiclevy_filing_runtime;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA filing GRANT EXECUTE ON FUNCTIONS TO civiclevy_filing_runtime;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA filing GRANT USAGE ON TYPES TO civiclevy_filing_runtime;

-- +goose Down
-- The schema and roles are shared by every database in the cluster. Rolling
-- them back would break sibling databases, so rollback is a forward migration.
SELECT 1;
