-- +goose Up
-- Registry owns every database object created by the migrations, including the
-- outbox, outbound instructions, idempotency receipts, job rows, statistics,
-- technical probe, goose's own version table and the audit chain. Move them
-- from public into the registry schema and separate the DDL owner from the
-- runtime session.
--
-- Roles are cluster-wide while every test creates its own database, so two
-- migrations can race to create or alter the same role. Shared-catalog writes
-- are conditional and retried on transient concurrent-update errors; a retry
-- re-reads the catalog so the committed winner supplies the desired state.
-- +goose StatementBegin
DO $$
DECLARE
    attempt integer;
    needs_change boolean;
BEGIN
    FOR attempt IN 1..100 LOOP
        EXIT WHEN EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'civiclevy_owner');
        BEGIN
            EXECUTE 'CREATE ROLE civiclevy_owner LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION';
            EXIT;
        EXCEPTION
            WHEN unique_violation OR duplicate_object OR SQLSTATE 'XX000'
                 OR SQLSTATE '40001' OR SQLSTATE '40P01' THEN
                PERFORM pg_sleep(0.01);
        END;
    END LOOP;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'civiclevy_owner') THEN
        RAISE EXCEPTION 'civiclevy_owner role could not be created';
    END IF;

    FOR attempt IN 1..100 LOOP
        EXIT WHEN EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'civiclevy_runtime');
        BEGIN
            EXECUTE 'CREATE ROLE civiclevy_runtime LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION';
            EXIT;
        EXCEPTION
            WHEN unique_violation OR duplicate_object OR SQLSTATE 'XX000'
                 OR SQLSTATE '40001' OR SQLSTATE '40P01' THEN
                PERFORM pg_sleep(0.01);
        END;
    END LOOP;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'civiclevy_runtime') THEN
        RAISE EXCEPTION 'civiclevy_runtime role could not be created';
    END IF;

    FOR attempt IN 1..100 LOOP
        SELECT NOT (rolcanlogin AND NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole
                    AND NOT rolinherit AND NOT rolreplication)
          INTO needs_change
          FROM pg_roles WHERE rolname = 'civiclevy_owner';
        EXIT WHEN NOT coalesce(needs_change, true);
        BEGIN
            EXECUTE 'ALTER ROLE civiclevy_owner LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION';
            EXIT;
        EXCEPTION
            WHEN SQLSTATE 'XX000' OR SQLSTATE '40001' OR SQLSTATE '40P01' THEN
                PERFORM pg_sleep(0.01);
        END;
    END LOOP;

    FOR attempt IN 1..100 LOOP
        SELECT NOT (rolcanlogin AND NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole
                    AND NOT rolinherit AND NOT rolreplication)
          INTO needs_change
          FROM pg_roles WHERE rolname = 'civiclevy_runtime';
        EXIT WHEN NOT coalesce(needs_change, true);
        BEGIN
            EXECUTE 'ALTER ROLE civiclevy_runtime LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION';
            EXIT;
        EXCEPTION
            WHEN SQLSTATE 'XX000' OR SQLSTATE '40001' OR SQLSTATE '40P01' THEN
                PERFORM pg_sleep(0.01);
        END;
    END LOOP;

    FOR attempt IN 1..100 LOOP
        SELECT NOT EXISTS (
            SELECT 1 FROM pg_db_role_setting s JOIN pg_roles r ON r.oid = s.setrole
            WHERE s.setdatabase = 0 AND r.rolname = 'civiclevy_owner'
              AND 'search_path=registry' = ANY (s.setconfig)
        ) INTO needs_change;
        EXIT WHEN NOT coalesce(needs_change, true);
        BEGIN
            EXECUTE 'ALTER ROLE civiclevy_owner SET search_path = registry';
            EXIT;
        EXCEPTION
            WHEN SQLSTATE 'XX000' OR SQLSTATE '40001' OR SQLSTATE '40P01' THEN
                PERFORM pg_sleep(0.01);
        END;
    END LOOP;

    FOR attempt IN 1..100 LOOP
        SELECT NOT EXISTS (
            SELECT 1 FROM pg_db_role_setting s JOIN pg_roles r ON r.oid = s.setrole
            WHERE s.setdatabase = 0 AND r.rolname = 'civiclevy_runtime'
              AND 'search_path=registry' = ANY (s.setconfig)
        ) INTO needs_change;
        EXIT WHEN NOT coalesce(needs_change, true);
        BEGIN
            EXECUTE 'ALTER ROLE civiclevy_runtime SET search_path = registry';
            EXIT;
        EXCEPTION
            WHEN SQLSTATE 'XX000' OR SQLSTATE '40001' OR SQLSTATE '40P01' THEN
                PERFORM pg_sleep(0.01);
        END;
    END LOOP;

    -- The owner may run the service pool under SET ROLE runtime, but the
    -- runtime role is never a member of the owner role.
    FOR attempt IN 1..100 LOOP
        SELECT NOT EXISTS (
            SELECT 1 FROM pg_auth_members m
            JOIN pg_roles granted ON granted.oid = m.roleid
            JOIN pg_roles member ON member.oid = m.member
            WHERE granted.rolname = 'civiclevy_runtime' AND member.rolname = 'civiclevy_owner'
        ) INTO needs_change;
        EXIT WHEN NOT coalesce(needs_change, true);
        BEGIN
            EXECUTE 'GRANT civiclevy_runtime TO civiclevy_owner';
            EXIT;
        EXCEPTION
            WHEN unique_violation OR duplicate_object OR SQLSTATE 'XX000'
                 OR SQLSTATE '40001' OR SQLSTATE '40P01' THEN
                PERFORM pg_sleep(0.01);
        END;
    END LOOP;
    IF (SELECT count(*) FROM pg_roles
        WHERE rolname IN ('civiclevy_owner', 'civiclevy_runtime')
          AND rolcanlogin AND NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole
          AND NOT rolinherit AND NOT rolreplication) <> 2 THEN
        RAISE EXCEPTION 'registry role attributes did not converge';
    END IF;
    IF (SELECT count(*) FROM pg_db_role_setting s JOIN pg_roles r ON r.oid = s.setrole
        WHERE s.setdatabase = 0 AND r.rolname IN ('civiclevy_owner', 'civiclevy_runtime')
          AND 'search_path=registry' = ANY (s.setconfig)) <> 2 THEN
        RAISE EXCEPTION 'registry role search_path did not converge';
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_auth_members m
        JOIN pg_roles granted ON granted.oid = m.roleid
        JOIN pg_roles member ON member.oid = m.member
        WHERE granted.rolname = 'civiclevy_runtime' AND member.rolname = 'civiclevy_owner') THEN
        RAISE EXCEPTION 'registry runtime membership did not converge';
    END IF;
END;
$$;
-- +goose StatementEnd

CREATE SCHEMA IF NOT EXISTS registry AUTHORIZATION civiclevy_owner;

-- +goose StatementBegin
DO $$
DECLARE
    item record;
BEGIN
    FOR item IN
        SELECT c.relname
        FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
        WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p', 'f')
          AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.objid = c.oid AND d.deptype = 'e')
        ORDER BY c.relname
    LOOP
        EXECUTE format('ALTER TABLE public.%I SET SCHEMA registry', item.relname);
    END LOOP;

    FOR item IN
        SELECT c.relname
        FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
        WHERE n.nspname = 'public' AND c.relkind = 'S'
          AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.objid = c.oid AND d.deptype = 'e')
        ORDER BY c.relname
    LOOP
        EXECUTE format('ALTER SEQUENCE public.%I SET SCHEMA registry', item.relname);
    END LOOP;

    FOR item IN
        SELECT c.relname, c.relkind
        FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
        WHERE n.nspname = 'public' AND c.relkind IN ('v', 'm')
          AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.objid = c.oid AND d.deptype = 'e')
        ORDER BY c.relname
    LOOP
        IF item.relkind = 'v' THEN
            EXECUTE format('ALTER VIEW public.%I SET SCHEMA registry', item.relname);
        ELSE
            EXECUTE format('ALTER MATERIALIZED VIEW public.%I SET SCHEMA registry', item.relname);
        END IF;
    END LOOP;

    FOR item IN
        SELECT p.proname, p.prokind, pg_get_function_identity_arguments(p.oid) AS args
        FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = 'public'
          AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.objid = p.oid AND d.deptype = 'e')
        ORDER BY p.proname, args
    LOOP
        IF item.prokind = 'p' THEN
            EXECUTE format('ALTER PROCEDURE public.%I(%s) SET SCHEMA registry', item.proname, item.args);
        ELSIF item.prokind = 'a' THEN
            EXECUTE format('ALTER AGGREGATE public.%I(%s) SET SCHEMA registry', item.proname, item.args);
        ELSE
            EXECUTE format('ALTER FUNCTION public.%I(%s) SET SCHEMA registry', item.proname, item.args);
        END IF;
    END LOOP;

    FOR item IN
        SELECT t.typname, t.typtype
        FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
        WHERE n.nspname = 'public' AND t.typtype IN ('d', 'e', 'r', 'm') AND t.typrelid = 0
          AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.objid = t.oid AND d.deptype = 'e')
        ORDER BY t.typname
    LOOP
        IF item.typtype = 'd' THEN
            EXECUTE format('ALTER DOMAIN public.%I SET SCHEMA registry', item.typname);
        ELSE
            EXECUTE format('ALTER TYPE public.%I SET SCHEMA registry', item.typname);
        END IF;
    END LOOP;

    -- Transfer ownership so only the owner role can run DDL or grant access.
    FOR item IN
        SELECT c.relname
        FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
        WHERE n.nspname = 'registry' AND c.relkind IN ('r', 'p', 'f')
        ORDER BY c.relname
    LOOP
        EXECUTE format('ALTER TABLE registry.%I OWNER TO civiclevy_owner', item.relname);
    END LOOP;
    FOR item IN
        SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
        WHERE n.nspname = 'registry' AND c.relkind = 'S' ORDER BY c.relname
    LOOP
        EXECUTE format('ALTER SEQUENCE registry.%I OWNER TO civiclevy_owner', item.relname);
    END LOOP;
    FOR item IN
        SELECT c.relname, c.relkind FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
        WHERE n.nspname = 'registry' AND c.relkind IN ('i', 'I') ORDER BY c.relname
    LOOP
        EXECUTE format('ALTER INDEX registry.%I OWNER TO civiclevy_owner', item.relname);
    END LOOP;
    FOR item IN
        SELECT c.relname, c.relkind FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
        WHERE n.nspname = 'registry' AND c.relkind IN ('v', 'm') ORDER BY c.relname
    LOOP
        IF item.relkind = 'v' THEN
            EXECUTE format('ALTER VIEW registry.%I OWNER TO civiclevy_owner', item.relname);
        ELSE
            EXECUTE format('ALTER MATERIALIZED VIEW registry.%I OWNER TO civiclevy_owner', item.relname);
        END IF;
    END LOOP;
    FOR item IN
        SELECT p.proname, p.prokind, pg_get_function_identity_arguments(p.oid) AS args
        FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = 'registry' ORDER BY p.proname, args
    LOOP
        IF item.prokind = 'p' THEN
            EXECUTE format('ALTER PROCEDURE registry.%I(%s) OWNER TO civiclevy_owner', item.proname, item.args);
        ELSIF item.prokind = 'a' THEN
            EXECUTE format('ALTER AGGREGATE registry.%I(%s) OWNER TO civiclevy_owner', item.proname, item.args);
        ELSE
            EXECUTE format('ALTER FUNCTION registry.%I(%s) OWNER TO civiclevy_owner', item.proname, item.args);
        END IF;
    END LOOP;
    FOR item IN
        SELECT t.typname, t.typtype FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
        WHERE n.nspname = 'registry' AND t.typtype IN ('d', 'e', 'r', 'm') AND t.typrelid = 0
        ORDER BY t.typname
    LOOP
        IF item.typtype = 'd' THEN
            EXECUTE format('ALTER DOMAIN registry.%I OWNER TO civiclevy_owner', item.typname);
        ELSE
            EXECUTE format('ALTER TYPE registry.%I OWNER TO civiclevy_owner', item.typname);
        END IF;
    END LOOP;
END;
$$;
-- +goose StatementEnd

ALTER SCHEMA registry OWNER TO civiclevy_owner;

-- Nothing in public is reachable by the registry roles or by PUBLIC. The
-- registry schema grants nothing to PUBLIC and each object below narrows the
-- runtime role to the privileges the service needs.
REVOKE ALL ON SCHEMA public FROM PUBLIC, civiclevy_owner, civiclevy_runtime;
REVOKE ALL ON ALL TABLES IN SCHEMA public FROM PUBLIC, civiclevy_owner, civiclevy_runtime;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM PUBLIC, civiclevy_owner, civiclevy_runtime;
REVOKE ALL ON ALL ROUTINES IN SCHEMA public FROM PUBLIC, civiclevy_owner, civiclevy_runtime;

REVOKE ALL ON SCHEMA registry FROM PUBLIC;
REVOKE ALL ON ALL TABLES IN SCHEMA registry FROM PUBLIC;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA registry FROM PUBLIC;
REVOKE ALL ON ALL ROUTINES IN SCHEMA registry FROM PUBLIC;

-- +goose StatementBegin
DO $$
DECLARE
    item record;
BEGIN
    FOR item IN
        SELECT t.typname FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
        WHERE n.nspname = 'registry' AND t.typtype IN ('d', 'e', 'r', 'm') AND t.typrelid = 0
    LOOP
        EXECUTE format('REVOKE ALL ON TYPE registry.%I FROM PUBLIC', item.typname);
        EXECUTE format('GRANT USAGE ON TYPE registry.%I TO civiclevy_runtime', item.typname);
    END LOOP;
END;
$$;
-- +goose StatementEnd

GRANT USAGE ON SCHEMA registry TO civiclevy_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA registry TO civiclevy_runtime;
GRANT USAGE ON ALL SEQUENCES IN SCHEMA registry TO civiclevy_runtime;
GRANT EXECUTE ON ALL ROUTINES IN SCHEMA registry TO civiclevy_runtime;

-- Views are read-only except the customs code projection, which the service
-- writes through its WITH CHECK OPTION. The audit and ownership projections
-- are read-only.
REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON registry.audit_source FROM civiclevy_runtime;
REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON registry.ownership_effective_interval FROM civiclevy_runtime;
REVOKE UPDATE, DELETE, TRUNCATE ON registry.customs_trader_code FROM civiclevy_runtime;

-- Append-only tables: insert and read only, never update, delete or truncate.
REVOKE UPDATE, DELETE, TRUNCATE ON
    registry.annual_segmentation,
    registry.application_receipt,
    registry.application_risk_score,
    registry.audit_link,
    registry.audit_record,
    registry.company_entry_attempt,
    registry.customs_hold_receipt,
    registry.customs_party_change,
    registry.customs_party_receipt,
    registry.duplicate_application_link,
    registry.emergency_grant,
    registry.entity_metadata_snapshot,
    registry.entry_risk_alert,
    registry.history_record,
    registry.mutation_audit,
    registry.owner_notice_history,
    registry.ownership_version,
    registry.pack_archive,
    registry.pass_revocation,
    registry.pass_revocation_request,
    registry.profile_change_set,
    registry.profile_effective_change,
    registry.profile_effective_interval,
    registry.profile_field_change,
    registry.registration_balance_snapshot,
    registry.risk_assessment,
    registry.segmentation_decision,
    registry.submission_evidence_catalogue,
    registry.taxpayer_activity,
    registry.taxpayer_status_decision,
    registry.type_registration_decision,
    registry.type_review_decision,
    registry.vat_decision,
    registry.verification_review
FROM civiclevy_runtime;

-- Records whose update is allowed while a decision is pending, but whose
-- deletion is always forbidden at runtime.
REVOKE DELETE, TRUNCATE ON
    registry.application_evidence,
    registry.business_succession,
    registry.legal_referral
FROM civiclevy_runtime;

-- The audit chain writes its head and links only through the insert triggers;
-- the checkpoint is sealed by the migration and never rewritten at runtime.
REVOKE INSERT, DELETE, TRUNCATE ON registry.audit_head FROM civiclevy_runtime;
REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON registry.audit_checkpoint FROM civiclevy_runtime;
REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON registry.goose_db_version FROM civiclevy_runtime;
REVOKE ALL ON SEQUENCE registry.goose_db_version_id_seq FROM civiclevy_runtime;

-- Objects created later by the owner in the registry schema follow the same
-- rules, so a future migration cannot silently widen PUBLIC or lose runtime
-- access to the objects it adds.
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA registry REVOKE ALL ON TABLES FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA registry REVOKE ALL ON SEQUENCES FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA registry REVOKE ALL ON FUNCTIONS FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA registry REVOKE ALL ON TYPES FROM PUBLIC;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA registry GRANT SELECT, INSERT ON TABLES TO civiclevy_runtime;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA registry GRANT USAGE ON SEQUENCES TO civiclevy_runtime;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA registry GRANT EXECUTE ON FUNCTIONS TO civiclevy_runtime;
ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA registry GRANT USAGE ON TYPES TO civiclevy_runtime;

-- +goose Down
-- The schema and roles are shared by every database in the cluster. Rolling
-- them back would break sibling databases, so rollback is a forward migration.
SELECT 1;
