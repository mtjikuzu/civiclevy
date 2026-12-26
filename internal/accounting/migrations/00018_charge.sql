-- +goose Up
CREATE TABLE accounting.charge (
    entry_id bigint PRIMARY KEY REFERENCES accounting.ledger_entry(id),
    liability_id bigint NOT NULL REFERENCES accounting.liability(id),
    component text NOT NULL CHECK (length(btrim(component)) > 0),
    covers_from date NOT NULL,
    covers_to date NOT NULL CHECK (covers_to >= covers_from),
    basis_minor bigint NOT NULL CHECK (basis_minor >= 0),
    due_minor bigint NOT NULL CHECK (due_minor >= 0),
    posted_minor bigint NOT NULL CHECK (posted_minor <> 0 AND posted_minor <= due_minor),
    capped boolean NOT NULL,
    run_id bigint REFERENCES accounting.job_run(id)
);
CREATE INDEX charge_by_component ON accounting.charge (liability_id, component, entry_id)
    INCLUDE (posted_minor);

CREATE TRIGGER charge_append_only BEFORE UPDATE OR DELETE ON accounting.charge
    FOR EACH ROW EXECUTE FUNCTION accounting.reject_journal_mutation();

ALTER TABLE accounting.charge OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.charge FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.charge TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.charge;
