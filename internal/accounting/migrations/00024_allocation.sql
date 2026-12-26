-- +goose Up
CREATE TABLE accounting.allocation (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entry_id bigint NOT NULL REFERENCES accounting.ledger_entry(id),
    credit_id bigint NOT NULL REFERENCES accounting.credit(id),
    liability_id bigint NOT NULL REFERENCES accounting.liability(id),
    component text NOT NULL CHECK (btrim(component) <> ''),
    amount_minor bigint NOT NULL CHECK (amount_minor > 0),
    policy jsonb NOT NULL CHECK (jsonb_typeof(policy) = 'object'),
    reverses_allocation_id bigint REFERENCES accounting.allocation(id) CHECK (reverses_allocation_id <> id),
    UNIQUE (entry_id, credit_id, liability_id, component)
);
CREATE UNIQUE INDEX allocation_reversed_once ON accounting.allocation (reverses_allocation_id)
    WHERE reverses_allocation_id IS NOT NULL;
CREATE INDEX allocation_by_credit ON accounting.allocation (credit_id, id);
CREATE INDEX allocation_by_component ON accounting.allocation (liability_id, component, id);

CREATE TRIGGER allocation_append_only BEFORE UPDATE OR DELETE ON accounting.allocation
    FOR EACH ROW EXECUTE FUNCTION accounting.reject_journal_mutation();

ALTER TABLE accounting.allocation OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.allocation FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.allocation TO civiclevy_accounting_runtime;
GRANT UPDATE (settlement, revision) ON accounting.liability TO civiclevy_accounting_runtime;

-- +goose Down
REVOKE UPDATE (settlement, revision) ON accounting.liability FROM civiclevy_accounting_runtime;
DROP TABLE accounting.allocation;
