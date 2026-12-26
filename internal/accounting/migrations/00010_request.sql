-- +goose Up
CREATE TABLE accounting.request (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    request_reference text GENERATED ALWAYS AS ('AR-' || id::text) STORED UNIQUE,
    kind text NOT NULL CHECK (btrim(kind) <> ''),
    state text NOT NULL DEFAULT 'draft' CHECK (state IN ('draft', 'pending_approval', 'cancelled')),
    taxpayer_reference text CHECK (btrim(taxpayer_reference) <> ''),
    office text NOT NULL CHECK (btrim(office) <> ''),
    payload jsonb NOT NULL CHECK (jsonb_typeof(payload) = 'object'),
    amount_minor bigint NOT NULL,
    pinned_schedule jsonb,
    maker text NOT NULL CHECK (btrim(maker) <> ''),
    parent_request_id bigint REFERENCES accounting.request(id),
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0)
);

CREATE INDEX request_work ON accounting.request (id DESC)
    WHERE state IN ('draft', 'pending_approval');

ALTER TABLE accounting.request OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.request FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT (kind, taxpayer_reference, office, payload, amount_minor, maker),
    UPDATE (state, payload, amount_minor, revision)
    ON accounting.request TO civiclevy_accounting_runtime;
GRANT USAGE ON SEQUENCE accounting.request_id_seq TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.request;
