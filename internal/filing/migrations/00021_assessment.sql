-- +goose Up
-- One immutable assessment per submitted return version. It pins every input
-- needed to repeat the calculation: the form version, pack edition and
-- checksum, formula engine version, rate rows used, input digest, computed
-- values and the tax due before and after assessment. Money is stored in
-- integer minor units. Lateness facts and refund hold flags are filled by
-- later items when they are in scope.
CREATE TABLE filing.assessment (
    "return"              text        NOT NULL,
    version_no            integer     NOT NULL CHECK (version_no >= 1),
    outcome               text        NOT NULL CHECK (outcome IN ('passed', 'corrected', 'failed')),
    definition_code       text        NOT NULL CHECK (length(definition_code) > 0),
    definition_version    integer     NOT NULL CHECK (definition_version >= 1),
    pack_edition          text        NOT NULL CHECK (length(pack_edition) > 0),
    pack_checksum         text        NOT NULL CHECK (pack_checksum ~ '^[0-9a-f]{64}$'),
    engine_version        integer     NOT NULL CHECK (engine_version >= 1),
    rule_rows             jsonb       NOT NULL DEFAULT '[]'::jsonb
                                      CHECK (jsonb_typeof(rule_rows) = 'array'),
    inputs_digest         text        NOT NULL CHECK (inputs_digest ~ '^[0-9a-f]{64}$'),
    computed              jsonb       NOT NULL DEFAULT '{}'::jsonb
                                      CHECK (jsonb_typeof(computed) = 'object'),
    declared_tax_due      bigint      NOT NULL,
    assessed_tax_due      bigint      NOT NULL,
    currency              text        NOT NULL CHECK (length(currency) > 0),
    due_date              text        NOT NULL CHECK (due_date ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'),
    filed_on              text        NOT NULL CHECK (filed_on ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'),
    days_late             integer     CHECK (days_late IS NULL OR days_late >= 0),
    lateness              jsonb       CHECK (lateness IS NULL OR jsonb_typeof(lateness) = 'object'),
    refund_flag           boolean,
    PRIMARY KEY ("return", version_no),
    CONSTRAINT assessment_version_key FOREIGN KEY ("return", version_no)
        REFERENCES filing.return_version ("return", version_no)
);
ALTER TABLE filing.assessment OWNER TO civiclevy_owner;

REVOKE ALL ON filing.assessment FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.assessment TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE FUNCTION filing.assessment_immutable() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'assessment rows are immutable';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.assessment_immutable() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.assessment_immutable() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER assessment_no_mutation
    BEFORE UPDATE OR DELETE ON filing.assessment
    FOR EACH ROW EXECUTE FUNCTION filing.assessment_immutable();

-- +goose Down
DROP TRIGGER assessment_no_mutation ON filing.assessment;
DROP FUNCTION filing.assessment_immutable();
DROP TABLE filing.assessment;
