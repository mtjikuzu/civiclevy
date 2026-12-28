-- Simulation migration 1 revoked all core privileges. Bootstrap both existing
-- and fresh installations after that role exists, without advancing goose.
DO $$
BEGIN
    IF has_schema_privilege('civiclevy_accounting_runtime', 'core', 'USAGE') THEN
        RETURN;
    END IF;

    GRANT USAGE ON SCHEMA core TO civiclevy_accounting_runtime;
    GRANT SELECT ON core.audit_source, core.audit_checkpoint TO civiclevy_accounting_runtime;
    GRANT SELECT, UPDATE ON core.audit_head TO civiclevy_accounting_runtime;
    GRANT SELECT, INSERT ON core.audit_link, core.audit_record, core.history_record,
        core.mutation_audit, core.pack_archive TO civiclevy_accounting_runtime;
    GRANT SELECT, INSERT, UPDATE, DELETE ON core.idempotency_record, core.job_run,
        core.job_item_failure TO civiclevy_accounting_runtime;
    GRANT USAGE ON ALL SEQUENCES IN SCHEMA core TO civiclevy_accounting_runtime;
    GRANT EXECUTE ON ALL ROUTINES IN SCHEMA core TO civiclevy_accounting_runtime;

    ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA core
        GRANT SELECT, INSERT ON TABLES TO civiclevy_accounting_runtime;
    ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA core
        GRANT USAGE ON SEQUENCES TO civiclevy_accounting_runtime;
    ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA core
        GRANT EXECUTE ON FUNCTIONS TO civiclevy_accounting_runtime;
    ALTER DEFAULT PRIVILEGES FOR ROLE civiclevy_owner IN SCHEMA core
        GRANT USAGE ON TYPES TO civiclevy_accounting_runtime;
END;
$$;
