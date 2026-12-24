-- +goose Up
-- Filing compares the registry's version 1 instruction with its own derivation
-- from registration facts. Comparisons are append-only records; authority is
-- one row per instruction kind and decides which answer is applied.
CREATE TABLE filing.derivation_authority (
    instruction_kind text        PRIMARY KEY CHECK (instruction_kind IN
                         ('start', 'pause', 'resume', 'truncate', 'restore', 'year_end', 'stub')),
    authority        text        NOT NULL DEFAULT 'instruction' CHECK (authority IN ('instruction', 'fact')),
    revision         integer     NOT NULL DEFAULT 1 CHECK (revision >= 1),
    updated_at       timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE filing.derivation_authority OWNER TO civiclevy_owner;

INSERT INTO filing.derivation_authority (instruction_kind, authority)
VALUES
    ('start', 'instruction'),
    ('pause', 'instruction'),
    ('resume', 'instruction'),
    ('truncate', 'instruction'),
    ('restore', 'instruction'),
    ('year_end', 'instruction'),
    ('stub', 'instruction')
ON CONFLICT (instruction_kind) DO NOTHING;

REVOKE ALL ON filing.derivation_authority FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, UPDATE ON filing.derivation_authority TO civiclevy_filing_runtime;

CREATE TABLE filing.derivation_comparison (
    id                      bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    instruction_kind        text        NOT NULL REFERENCES filing.derivation_authority(instruction_kind),
    instruction_reference   text        NOT NULL CHECK (length(instruction_reference) > 0),
    registration_reference  text        NOT NULL DEFAULT '',
    instruction_periods     jsonb       NOT NULL DEFAULT '[]'::jsonb,
    derived_periods         jsonb       NOT NULL DEFAULT '[]'::jsonb,
    result                  text        NOT NULL CHECK (result IN ('agree', 'differ')),
    source_event            text        NOT NULL DEFAULT '',
    recorded_at             timestamptz NOT NULL,
    CONSTRAINT derivation_comparison_instruction_key UNIQUE (instruction_kind, instruction_reference),
    CONSTRAINT derivation_comparison_instruction_periods_array
        CHECK (jsonb_typeof(instruction_periods) = 'array'),
    CONSTRAINT derivation_comparison_derived_periods_array
        CHECK (jsonb_typeof(derived_periods) = 'array')
);
ALTER TABLE filing.derivation_comparison OWNER TO civiclevy_owner;
ALTER SEQUENCE filing.derivation_comparison_id_seq OWNER TO civiclevy_owner;

CREATE INDEX derivation_comparison_recorded_idx
    ON filing.derivation_comparison (result, recorded_at DESC, id DESC);

REVOKE ALL ON filing.derivation_comparison FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
REVOKE ALL ON SEQUENCE filing.derivation_comparison_id_seq FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.derivation_comparison TO civiclevy_filing_runtime;
GRANT USAGE, SELECT ON SEQUENCE filing.derivation_comparison_id_seq TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE FUNCTION filing.derivation_comparison_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'derivation_comparison is append-only';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.derivation_comparison_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.derivation_comparison_append_only() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER derivation_comparison_no_mutation
    BEFORE UPDATE OR DELETE ON filing.derivation_comparison
    FOR EACH ROW EXECUTE FUNCTION filing.derivation_comparison_append_only();

-- +goose Down
DROP TRIGGER derivation_comparison_no_mutation ON filing.derivation_comparison;
DROP FUNCTION filing.derivation_comparison_append_only();
DROP INDEX derivation_comparison_recorded_idx;
DROP TABLE filing.derivation_comparison;
DROP TABLE filing.derivation_authority;
