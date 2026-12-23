-- +goose Up
-- The simulated Customs inbox becomes visible only with the registry commit.
CREATE TABLE customs_party_receipt (
    taxpayer text NOT NULL REFERENCES taxpayer(reference),
    revision integer NOT NULL CHECK (revision > 0),
    payload jsonb NOT NULL CHECK (payload ? 'trader_id'),
    instrument text NOT NULL,
    pack_version text NOT NULL,
    received_at timestamptz NOT NULL,
    PRIMARY KEY (taxpayer, revision)
);
CREATE TRIGGER protect_customs_party BEFORE UPDATE OR DELETE ON customs_party_receipt
    FOR EACH ROW EXECUTE FUNCTION reject_history_record_mutation();

-- +goose Down
DROP TABLE customs_party_receipt;
