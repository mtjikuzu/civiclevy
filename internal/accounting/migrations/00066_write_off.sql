-- +goose Up
-- A write-off records the tier and whether it extinguishes the legal debt.
-- Written-off debt leaves collectable arrears but stays on the statement until
-- a reinstatement entry points at it.
CREATE TABLE accounting.write_off (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    write_off_reference text GENERATED ALWAYS AS ('WO-' || id::text) STORED UNIQUE,
    liability_id bigint NOT NULL REFERENCES accounting.liability(id),
    tier text NOT NULL CHECK (tier IN ('W1', 'W2', 'W3', 'W4')),
    extinguishes boolean NOT NULL,
    amount_minor bigint NOT NULL CHECK (amount_minor > 0),
    entry_id bigint NOT NULL UNIQUE REFERENCES accounting.ledger_entry(id),
    reinstated_by_entry_id bigint UNIQUE REFERENCES accounting.ledger_entry(id),
    CHECK (reinstated_by_entry_id IS NULL OR NOT extinguishes)
);
CREATE INDEX write_off_by_liability ON accounting.write_off (liability_id, id);

ALTER TABLE accounting.write_off OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.write_off FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT, UPDATE (reinstated_by_entry_id)
    ON accounting.write_off TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.write_off;
