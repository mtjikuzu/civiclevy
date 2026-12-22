-- +goose Up
CREATE TABLE company_entry_attempt (
    application text NOT NULL,
    revision integer NOT NULL,
    attempt integer NOT NULL CHECK (attempt > 0),
    correlation text NOT NULL,
    actor text NOT NULL,
    pack_version text NOT NULL,
    outcome text NOT NULL CHECK (outcome IN ('verified', 'pending', 'blocked', 'unverified', 'unavailable')),
    sealed_facts bytea,
    recorded_at timestamptz NOT NULL,
    retry_at timestamptz,
    PRIMARY KEY (application, revision, attempt),
    FOREIGN KEY (application, revision) REFERENCES party_application_version(application, revision),
    CHECK ((outcome = 'verified') = (sealed_facts IS NOT NULL)),
    CHECK ((outcome = 'pending') = (retry_at IS NOT NULL))
);
CREATE INDEX company_entry_due ON company_entry_attempt (retry_at) WHERE retry_at IS NOT NULL;
CREATE TRIGGER company_entry_immutable BEFORE UPDATE OR DELETE ON company_entry_attempt
    FOR EACH ROW EXECUTE FUNCTION reject_history_record_mutation();

-- +goose Down
DROP TABLE company_entry_attempt;
