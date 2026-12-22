-- +goose Up
CREATE INDEX party_verified_eid ON party_profile_version ((profile->>'eid_hash'))
    WHERE profile ? 'eid_hash';

-- The estate flag is separate from the taxpayer's terminal status.
CREATE TABLE civil_estate (
    event_reference text PRIMARY KEY CHECK (length(btrim(event_reference)) > 0),
    case_reference text NOT NULL UNIQUE REFERENCES taxpayer_status_request(reference),
    confirmation jsonb NOT NULL,
    received_at timestamptz NOT NULL
);

-- Local consumer inbox, committed atomically with the estate and case.
CREATE TABLE non_filer_penalty_stop (
    case_reference text PRIMARY KEY REFERENCES civil_estate(case_reference),
    taxpayer text NOT NULL REFERENCES taxpayer(reference),
    received_at timestamptz NOT NULL
);

-- +goose Down
DROP TABLE non_filer_penalty_stop;
DROP TABLE civil_estate;
DROP INDEX party_verified_eid;
