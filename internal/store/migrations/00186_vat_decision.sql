-- +goose Up
CREATE TABLE pack_archive (
    checksum text PRIMARY KEY CHECK (length(checksum) = 64),
    edition bytea NOT NULL
);

CREATE TABLE vat_decision (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    target text NOT NULL CHECK (target <> ''),
    phase text NOT NULL CHECK (phase IN ('submission', 'approval', 'activation', 'reactivation', 'amendment', 'review')),
    input_reference text NOT NULL CHECK (input_reference <> ''),
    input_revision integer NOT NULL CHECK (input_revision > 0),
    checksum text NOT NULL REFERENCES pack_archive,
    basis jsonb NOT NULL,
    evaluation_day text GENERATED ALWAYS AS (basis->>'Day') STORED NOT NULL,
    rule_id text GENERATED ALWAYS AS (basis->>'rule_id') STORED NOT NULL,
    row_id text GENERATED ALWAYS AS (basis->>'RowID') STORED NOT NULL
);
CREATE INDEX vat_decision_target ON vat_decision (target, phase, id);

CREATE TRIGGER pack_archive_immutable
    BEFORE UPDATE OR DELETE OR TRUNCATE ON pack_archive
    FOR EACH STATEMENT EXECUTE FUNCTION reject_history_record_mutation();
CREATE TRIGGER vat_decision_immutable
    BEFORE UPDATE OR DELETE OR TRUNCATE ON vat_decision
    FOR EACH STATEMENT EXECUTE FUNCTION reject_history_record_mutation();

-- +goose Down
DROP TABLE vat_decision;
DROP TABLE pack_archive;
