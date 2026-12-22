-- +goose Up
-- The application revision identifies the proposal before a party exists.
ALTER TABLE shared_bank_request ALTER COLUMN party DROP NOT NULL,
    ADD CONSTRAINT cleared_bank_has_party CHECK (NOT cleared OR party IS NOT NULL);

ALTER TABLE risk_signal DROP CONSTRAINT risk_signal_kind,
    ADD CONSTRAINT risk_signal_kind CHECK (
        (signal_type = 'shared_bank_reference' AND severity = 'elevated' AND related_parties = '[]')
        OR (signal_type = 'shared_physical_address' AND severity = 'advisory'
            AND bank_reference = '' AND related_parties = '[]')
        OR (signal_type = 'shared_control' AND severity = 'advisory' AND bank_reference = ''
            AND jsonb_array_length(related_parties) > 0)
    );

-- Profiles have at most one address per use. Keep unit and geographic fields
-- separate, ignoring only case and whitespace. Missing locations never match.
-- +goose StatementBegin
CREATE FUNCTION physical_address_key(profile jsonb) RETURNS text[]
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE AS $$
    SELECT ARRAY(
        SELECT lower(btrim(regexp_replace(coalesce(a->>field, ''), '[[:space:]]+', ' ', 'g')))
        FROM unnest(ARRAY['first_line','second_line','locality','region','postal_code','country'])
            WITH ORDINALITY AS fields(field, position)
        ORDER BY position
    )
    FROM jsonb_path_query_first(profile, '$.addresses[*] ? (@.use == "physical")') a
    WHERE a->>'first_line' ~ '[^[:space:]]' AND a->>'country' ~ '[^[:space:]]'
$$;
-- +goose StatementEnd
CREATE INDEX party_physical_address ON party_profile_version USING hash (physical_address_key(profile));

-- +goose Down
DROP INDEX party_physical_address;
DROP FUNCTION physical_address_key(jsonb);
DELETE FROM risk_signal WHERE signal_type = 'shared_physical_address';
DELETE FROM risk_signal s USING shared_bank_request b
    WHERE b.party IS NULL AND s.application=b.application
      AND s.application_revision=b.application_revision AND s.signal_type='shared_bank_reference';
DELETE FROM shared_bank_request WHERE party IS NULL;
ALTER TABLE shared_bank_request DROP CONSTRAINT cleared_bank_has_party,
    ALTER COLUMN party SET NOT NULL;
ALTER TABLE risk_signal DROP CONSTRAINT risk_signal_kind,
    ADD CONSTRAINT risk_signal_kind CHECK (
        (signal_type = 'shared_bank_reference' AND severity = 'elevated' AND related_parties = '[]')
        OR (signal_type = 'shared_control' AND severity = 'advisory' AND bank_reference = ''
            AND jsonb_array_length(related_parties) > 0)
    );
