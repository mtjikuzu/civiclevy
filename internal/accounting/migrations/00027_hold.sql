-- +goose Up
-- A hold records why a slice of a liability is excluded from collection.
-- The read item A4o reads holds; placement and state changes belong to A4k.
CREATE TABLE accounting.hold (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    source text NOT NULL CHECK (length(btrim(source)) > 0),
    hold_reference text NOT NULL CHECK (length(btrim(hold_reference)) > 0),
    kind text NOT NULL CHECK (kind IN ('dispute', 'relief', 'extension', 'plan', 'refund_verify')),
    account_id bigint NOT NULL REFERENCES accounting.taxpayer_account(id),
    liability_id bigint REFERENCES accounting.liability(id),
    amount_minor bigint CHECK (amount_minor IS NULL OR amount_minor >= 0),
    stops_interest boolean NOT NULL,
    stops_penalty boolean NOT NULL,
    stops_collection boolean NOT NULL,
    effective_from timestamptz NOT NULL,
    effective_to timestamptz,
    state text NOT NULL CHECK (state IN ('active', 'lifted')),
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    UNIQUE (source, hold_reference),
    CHECK (effective_to IS NULL OR effective_to >= effective_from),
    FOREIGN KEY (liability_id, account_id) REFERENCES accounting.liability (id, account_id)
);
CREATE INDEX hold_by_liability ON accounting.hold (liability_id, state, id);

ALTER TABLE accounting.hold OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.hold FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT ON accounting.hold TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.hold;
