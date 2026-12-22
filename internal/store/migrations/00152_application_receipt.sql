-- +goose Up
CREATE TABLE application_receipt (
    application text PRIMARY KEY REFERENCES party_application(reference),
    original jsonb NOT NULL,
    CHECK (original->>'reference' = application AND NOT original ? 'watermark')
);

CREATE TRIGGER application_receipt_immutable
    BEFORE UPDATE OR DELETE ON application_receipt
    FOR EACH ROW EXECUTE FUNCTION reject_history_record_mutation();

-- +goose Down
DROP TABLE application_receipt;
