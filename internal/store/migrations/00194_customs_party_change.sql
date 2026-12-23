-- +goose Up
-- Source versions and outbound receipt revisions are independent sequences.
CREATE TABLE customs_party_change (
    taxpayer text NOT NULL REFERENCES taxpayer(reference),
    version bigint NOT NULL CHECK (version > 0),
    payload jsonb NOT NULL,
    application text UNIQUE REFERENCES party_application(reference),
    status_request text UNIQUE REFERENCES type_registration_status_request(reference),
    actor text NOT NULL,
    request_id text NOT NULL,
    instrument text NOT NULL,
    pack_version text NOT NULL,
    received_at timestamptz NOT NULL,
    PRIMARY KEY (taxpayer, version)
);
CREATE TRIGGER protect_customs_change BEFORE UPDATE OR DELETE ON customs_party_change
    FOR EACH ROW EXECUTE FUNCTION reject_history_record_mutation();

-- +goose Down
DROP TABLE customs_party_change;
