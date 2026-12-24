-- +goose Up
-- Filing's own copy of the registration facts it consumes from the registry
-- snapshot. One row per registration, refreshed inside the event transaction.
CREATE TABLE filing.registration_view (
    registration_reference text        PRIMARY KEY CHECK (length(registration_reference) > 0),
    taxpayer_reference     text        NOT NULL DEFAULT '',
    tin                    text        NOT NULL DEFAULT '',
    tax_type               text        NOT NULL DEFAULT '',
    branch_reference       text        NOT NULL DEFAULT '',
    fin                    text        NOT NULL DEFAULT '',
    office                 text        NOT NULL DEFAULT '',
    segment                text        NOT NULL DEFAULT '',
    owner_principal        text        NOT NULL DEFAULT '',
    parent_state           text        NOT NULL DEFAULT '',
    state                  text        NOT NULL DEFAULT '',
    effective_start        text        NOT NULL DEFAULT '',
    effective_end          text        NOT NULL DEFAULT '',
    frequency              text        NOT NULL DEFAULT '',
    fiscal_year_end        text        NOT NULL DEFAULT '',
    dormant                boolean     NOT NULL DEFAULT false,
    exempt                 boolean     NOT NULL DEFAULT false,
    details_version        integer     NOT NULL DEFAULT 0 CHECK (details_version >= 0),
    source_revision        integer     NOT NULL DEFAULT 0 CHECK (source_revision >= 0),
    snapshot_cutoff        timestamptz,
    view_state             text        NOT NULL CHECK (view_state IN ('bootstrapping', 'ready', 'stale')),
    revision               integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    CONSTRAINT registration_view_effective_dates_check
        CHECK (length(effective_end) = 0 OR length(effective_start) = 0 OR effective_end >= effective_start)
);
ALTER TABLE filing.registration_view OWNER TO civiclevy_owner;

REVOKE ALL ON filing.registration_view FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON filing.registration_view TO civiclevy_filing_runtime;

-- Append-only dated facts behind the view, kept so a derivation can be
-- replayed from the same effective intervals and values.
CREATE TABLE filing.registration_view_fact (
    id                     bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    registration_reference text        NOT NULL CHECK (length(registration_reference) > 0),
    kind                   text        NOT NULL CHECK (kind IN
                             ('state', 'frequency', 'year_end', 'exemption', 'cessation_case', 'assignment')),
    effective_from         text        NOT NULL CHECK (length(effective_from) > 0),
    effective_until        text        NOT NULL DEFAULT '',
    value                  jsonb       NOT NULL,
    recorded_at            timestamptz NOT NULL,
    source_event           text        NOT NULL DEFAULT '',
    supersedes             bigint      REFERENCES filing.registration_view_fact(id),
    CONSTRAINT registration_view_fact_effective_dates_check
        CHECK (length(effective_until) = 0 OR effective_until >= effective_from),
    CONSTRAINT registration_view_fact_value_object
        CHECK (jsonb_typeof(value) = 'object')
);
ALTER TABLE filing.registration_view_fact OWNER TO civiclevy_owner;
ALTER SEQUENCE filing.registration_view_fact_id_seq OWNER TO civiclevy_owner;

REVOKE ALL ON filing.registration_view_fact FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.registration_view_fact TO civiclevy_filing_runtime;
REVOKE ALL ON SEQUENCE filing.registration_view_fact_id_seq FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT USAGE, SELECT ON SEQUENCE filing.registration_view_fact_id_seq TO civiclevy_filing_runtime;

CREATE INDEX registration_view_fact_registration_idx
    ON filing.registration_view_fact (registration_reference, kind, id);

-- +goose StatementBegin
CREATE FUNCTION filing.registration_view_fact_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'registration_view_fact is append-only';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.registration_view_fact_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.registration_view_fact_append_only() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER registration_view_fact_no_mutation
    BEFORE UPDATE OR DELETE ON filing.registration_view_fact
    FOR EACH ROW EXECUTE FUNCTION filing.registration_view_fact_append_only();

-- +goose Down
DROP TRIGGER registration_view_fact_no_mutation ON filing.registration_view_fact;
DROP FUNCTION filing.registration_view_fact_append_only();
DROP INDEX registration_view_fact_registration_idx;
DROP TABLE filing.registration_view_fact;
DROP TABLE filing.registration_view;
