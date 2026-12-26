-- +goose Up
-- One initial fill per Accounting installation. The cursor advances in the
-- transaction that installs its page. Completion switches the inbox to live.
CREATE TABLE accounting.registration_fill (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    after_reference text NOT NULL DEFAULT '',
    complete boolean NOT NULL DEFAULT false
);

CREATE TABLE accounting.registration_buffer (
    position bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    change jsonb NOT NULL
);

ALTER TABLE accounting.registration_fill OWNER TO civiclevy_owner;
ALTER TABLE accounting.registration_buffer OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.registration_fill, accounting.registration_buffer
    FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT, UPDATE ON accounting.registration_fill TO civiclevy_accounting_runtime;
GRANT SELECT, INSERT, DELETE ON accounting.registration_buffer TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.registration_buffer;
DROP TABLE accounting.registration_fill;
