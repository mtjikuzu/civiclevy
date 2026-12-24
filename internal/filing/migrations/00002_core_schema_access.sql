-- +goose Up
-- Filing shares the core audit, idempotency, job and pack archive tables with
-- the registry under the same narrow grants and resolves them after its own
-- schema. The core schema itself is created and populated by the registry
-- migration set, which runs first.
--
-- Filing's first migration created the runtime role and set its cluster-wide
-- search_path to filing. Older databases migrated in parallel still replay
-- that migration, so the current database carries an explicit override while
-- the global role setting also converges to the shared path.
-- +goose StatementBegin
DO $$
DECLARE
    role_name text := 'civiclevy_filing_runtime';
    attempt integer;
    needs_change boolean;
BEGIN
    FOR attempt IN 1..100 LOOP
        SELECT NOT EXISTS (
            SELECT 1 FROM pg_db_role_setting s JOIN pg_roles r ON r.oid = s.setrole
            WHERE s.setdatabase = 0 AND r.rolname = role_name
              AND 'search_path=filing, core' = ANY (s.setconfig)
        ) INTO needs_change;
        EXIT WHEN NOT coalesce(needs_change, true);
        BEGIN
            EXECUTE format('ALTER ROLE %I SET search_path = filing, core', role_name);
            EXIT;
        EXCEPTION
            WHEN SQLSTATE 'XX000' OR SQLSTATE '40001' OR SQLSTATE '40P01' THEN
                PERFORM pg_sleep(0.01);
        END;
    END LOOP;

    FOR attempt IN 1..100 LOOP
        SELECT NOT EXISTS (
            SELECT 1 FROM pg_db_role_setting s
            JOIN pg_roles r ON r.oid = s.setrole
            JOIN pg_database d ON d.oid = s.setdatabase
            WHERE d.datname = current_database() AND r.rolname = role_name
              AND 'search_path=filing, core' = ANY (s.setconfig)
        ) INTO needs_change;
        EXIT WHEN NOT coalesce(needs_change, true);
        BEGIN
            EXECUTE format('ALTER ROLE %I IN DATABASE %I SET search_path = filing, core',
                role_name, current_database());
            EXIT;
        EXCEPTION
            WHEN SQLSTATE 'XX000' OR SQLSTATE '40001' OR SQLSTATE '40P01' THEN
                PERFORM pg_sleep(0.01);
        END;
    END LOOP;
END;
$$;
-- +goose StatementEnd

REVOKE ALL ON SCHEMA core FROM civiclevy_filing_runtime;
REVOKE ALL ON ALL TABLES IN SCHEMA core FROM civiclevy_filing_runtime;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA core FROM civiclevy_filing_runtime;
REVOKE ALL ON ALL ROUTINES IN SCHEMA core FROM civiclevy_filing_runtime;

GRANT USAGE ON SCHEMA core TO civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA core TO civiclevy_filing_runtime;
GRANT USAGE ON ALL SEQUENCES IN SCHEMA core TO civiclevy_filing_runtime;
GRANT EXECUTE ON ALL ROUTINES IN SCHEMA core TO civiclevy_filing_runtime;

REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON core.audit_source FROM civiclevy_filing_runtime;

REVOKE UPDATE, DELETE, TRUNCATE ON
    core.audit_link,
    core.audit_record,
    core.history_record,
    core.mutation_audit,
    core.pack_archive
FROM civiclevy_filing_runtime;

REVOKE INSERT, DELETE, TRUNCATE ON core.audit_head FROM civiclevy_filing_runtime;
REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON core.audit_checkpoint FROM civiclevy_filing_runtime;

ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA core GRANT SELECT, INSERT ON TABLES TO civiclevy_filing_runtime;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA core GRANT USAGE ON SEQUENCES TO civiclevy_filing_runtime;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA core GRANT EXECUTE ON FUNCTIONS TO civiclevy_filing_runtime;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA core GRANT USAGE ON TYPES TO civiclevy_filing_runtime;

-- +goose Down
-- The shared core schema and role grants are shared by every module database.
SELECT 1;
