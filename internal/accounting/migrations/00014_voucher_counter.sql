-- +goose Up
CREATE TABLE accounting.voucher_counter (
    fiscal_year integer NOT NULL CHECK (fiscal_year BETWEEN 1 AND 9999),
    type text NOT NULL CHECK (type ~ '^[A-Z0-9]{2}$'),
    last_number integer NOT NULL CHECK (last_number BETWEEN 1 AND 999999),
    PRIMARY KEY (fiscal_year, type)
);

ALTER TABLE accounting.voucher_counter OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.voucher_counter FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT, UPDATE (last_number)
    ON accounting.voucher_counter TO civiclevy_accounting_runtime;

ALTER TABLE accounting.request ADD COLUMN voucher_number text UNIQUE
    CHECK (voucher_number ~ '^[0-9]{2}[A-Z0-9]{2}[0-9]{6}$');
GRANT UPDATE (voucher_number) ON accounting.request TO civiclevy_accounting_runtime;

-- +goose Down
ALTER TABLE accounting.request DROP COLUMN voucher_number;
DROP TABLE accounting.voucher_counter;
