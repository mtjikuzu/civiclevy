-- +goose Up
-- NULL denotes an immutable pre-index declaration. Screen those by opening
-- the current version, without rewriting any historical declarations.
ALTER TABLE ownership_version ADD COLUMN person_keys text[];
CREATE INDEX ownership_person_keys ON ownership_version USING gin (person_keys);
CREATE INDEX ownership_unindexed ON ownership_version (taxpayer) WHERE person_keys IS NULL;

ALTER TABLE risk_signal
    DROP CONSTRAINT risk_signal_signal_type_check,
    DROP CONSTRAINT risk_signal_severity_check,
    ADD COLUMN related_parties jsonb NOT NULL DEFAULT '[]',
    ADD CONSTRAINT risk_signal_kind CHECK (
        (signal_type = 'shared_bank_reference' AND severity = 'elevated' AND related_parties = '[]')
        OR (signal_type = 'shared_control' AND severity = 'advisory' AND bank_reference = ''
            AND jsonb_array_length(related_parties) > 0)
    );

-- +goose Down
DELETE FROM risk_signal WHERE signal_type = 'shared_control';
ALTER TABLE risk_signal
    DROP CONSTRAINT risk_signal_kind,
    DROP COLUMN related_parties,
    ADD CONSTRAINT risk_signal_signal_type_check CHECK (signal_type = 'shared_bank_reference'),
    ADD CONSTRAINT risk_signal_severity_check CHECK (severity = 'elevated');
ALTER TABLE ownership_version DROP COLUMN person_keys;
