-- +goose Up
-- Shared mechanisms move from registry into their own core schema so both
-- modules use one audit chain, idempotency store, job lease table and pack
-- archive without either runtime role reaching the other module's tables.
--
-- Objects are moved rather than recreated so their identity sequences,
-- indexes, triggers and grant history follow them. The trigger functions move
-- with the chain and rejection triggers they serve; registry triggers keep
-- their OIDs and follow the moved functions automatically.
CREATE SCHEMA IF NOT EXISTS core AUTHORIZATION civiclevy_owner;
ALTER SCHEMA core OWNER TO civiclevy_owner;

-- vat_decision stays with the registry. Foreign keys must not cross module
-- schemas, so the archive reference is maintained by the writer and replay
-- joins by checksum.
ALTER TABLE registry.vat_decision DROP CONSTRAINT vat_decision_checksum_fkey;

ALTER TABLE registry.audit_record SET SCHEMA core;
ALTER TABLE registry.history_record SET SCHEMA core;
ALTER TABLE registry.mutation_audit SET SCHEMA core;
ALTER TABLE registry.audit_link SET SCHEMA core;
ALTER TABLE registry.audit_head SET SCHEMA core;
ALTER TABLE registry.audit_checkpoint SET SCHEMA core;
ALTER TABLE registry.idempotency_record SET SCHEMA core;
ALTER TABLE registry.job_run SET SCHEMA core;
ALTER TABLE registry.job_item_failure SET SCHEMA core;
ALTER TABLE registry.pack_archive SET SCHEMA core;

ALTER VIEW registry.audit_source SET SCHEMA core;

ALTER FUNCTION registry.audit_payload(text, anyelement) SET SCHEMA core;
ALTER FUNCTION registry.append_audit_link(text, bigint, bytea) SET SCHEMA core;
ALTER FUNCTION registry.chain_audit_insert() SET SCHEMA core;
ALTER FUNCTION registry.reject_audit_record_mutation() SET SCHEMA core;
ALTER FUNCTION registry.reject_history_record_mutation() SET SCHEMA core;
ALTER FUNCTION registry.reject_mutation_audit_mutation() SET SCHEMA core;

-- Nothing in core is reachable by PUBLIC. The registry runtime role receives
-- read, insert and update rights where its work needs them, then the shared
-- append-only limits narrow them back to the same rules registry enforced.
REVOKE ALL ON SCHEMA core FROM PUBLIC, civiclevy_runtime;
REVOKE ALL ON ALL TABLES IN SCHEMA core FROM PUBLIC, civiclevy_runtime;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA core FROM PUBLIC, civiclevy_runtime;
REVOKE ALL ON ALL ROUTINES IN SCHEMA core FROM PUBLIC, civiclevy_runtime;

GRANT USAGE ON SCHEMA core TO civiclevy_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA core TO civiclevy_runtime;
GRANT USAGE ON ALL SEQUENCES IN SCHEMA core TO civiclevy_runtime;
GRANT EXECUTE ON ALL ROUTINES IN SCHEMA core TO civiclevy_runtime;

REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON core.audit_source FROM civiclevy_runtime;

REVOKE UPDATE, DELETE, TRUNCATE ON
    core.audit_link,
    core.audit_record,
    core.history_record,
    core.mutation_audit,
    core.pack_archive
FROM civiclevy_runtime;

REVOKE INSERT, DELETE, TRUNCATE ON core.audit_head FROM civiclevy_runtime;
REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON core.audit_checkpoint FROM civiclevy_runtime;

ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA core REVOKE ALL ON TABLES FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA core REVOKE ALL ON SEQUENCES FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA core REVOKE ALL ON FUNCTIONS FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA core REVOKE ALL ON TYPES FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA core GRANT SELECT, INSERT ON TABLES TO civiclevy_runtime;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA core GRANT USAGE ON SEQUENCES TO civiclevy_runtime;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA core GRANT EXECUTE ON FUNCTIONS TO civiclevy_runtime;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA core GRANT USAGE ON TYPES TO civiclevy_runtime;

-- Both registry roles keep their module schema first and resolve shared core
-- objects next, so existing unqualified queries stay unchanged.
--
-- Role settings are cluster-wide while test databases are created in
-- parallel. Older migrations in a sibling database can still set the global
-- role setting, so the current database also carries an explicit override.
-- +goose StatementBegin
DO $$
DECLARE
    role_name text;
    attempt integer;
    needs_change boolean;
BEGIN
    FOREACH role_name IN ARRAY ARRAY['civiclevy_owner', 'civiclevy_runtime'] LOOP
        FOR attempt IN 1..100 LOOP
            SELECT NOT EXISTS (
                SELECT 1 FROM pg_db_role_setting s JOIN pg_roles r ON r.oid = s.setrole
                WHERE s.setdatabase = 0 AND r.rolname = role_name
                  AND 'search_path=registry, core' = ANY (s.setconfig)
            ) INTO needs_change;
            EXIT WHEN NOT coalesce(needs_change, true);
            BEGIN
                EXECUTE format('ALTER ROLE %I SET search_path = registry, core', role_name);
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
                  AND 'search_path=registry, core' = ANY (s.setconfig)
            ) INTO needs_change;
            EXIT WHEN NOT coalesce(needs_change, true);
            BEGIN
                EXECUTE format('ALTER ROLE %I IN DATABASE %I SET search_path = registry, core',
                    role_name, current_database());
                EXIT;
            EXCEPTION
                WHEN SQLSTATE 'XX000' OR SQLSTATE '40001' OR SQLSTATE '40P01' THEN
                    PERFORM pg_sleep(0.01);
            END;
        END LOOP;
    END LOOP;
END;
$$;
-- +goose StatementEnd

-- +goose Down
-- The shared schema is used by every module and the move is forward only.
SELECT 1;
