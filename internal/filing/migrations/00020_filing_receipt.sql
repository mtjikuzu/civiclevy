-- +goose Up
-- One signed receipt per accepted return version. References come from a
-- sequence so a refused submission consumes no number; a unique key on the
-- version stops any second path from issuing another receipt.
CREATE SEQUENCE filing.filing_receipt_reference_seq
    AS bigint
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;
ALTER SEQUENCE filing.filing_receipt_reference_seq OWNER TO civiclevy_owner;

CREATE TABLE filing.filing_receipt (
    reference            text        NOT NULL DEFAULT ('receipt-' || lpad(nextval('filing.filing_receipt_reference_seq')::text, 6, '0')),
    "return"             text        NOT NULL,
    version_no           integer     NOT NULL CHECK (version_no >= 1),
    kind                 text        NOT NULL CHECK (kind IN ('electronic', 'fact_of_filing')),
    serial               text        NOT NULL UNIQUE CHECK (length(serial) > 0),
    digest               text        NOT NULL CHECK (digest ~ '^[0-9a-f]{64}$'),
    issued_at            timestamptz NOT NULL,
    credential_reference text        NOT NULL UNIQUE CHECK (length(credential_reference) > 0),
    credential           text        NOT NULL CHECK (length(credential) > 0),
    print_count          integer     NOT NULL DEFAULT 0 CHECK (print_count >= 0),
    revoked_at           timestamptz,
    PRIMARY KEY (reference),
    UNIQUE ("return", version_no),
    CONSTRAINT filing_receipt_version_key FOREIGN KEY ("return", version_no)
        REFERENCES filing.return_version ("return", version_no),
    CONSTRAINT filing_receipt_revoked_check CHECK (revoked_at IS NULL OR revoked_at >= issued_at)
);
ALTER TABLE filing.filing_receipt OWNER TO civiclevy_owner;

REVOKE ALL ON filing.filing_receipt FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
REVOKE ALL ON SEQUENCE filing.filing_receipt_reference_seq FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT SELECT, INSERT ON filing.filing_receipt TO civiclevy_filing_runtime;
GRANT USAGE, SELECT ON SEQUENCE filing.filing_receipt_reference_seq TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE FUNCTION filing.filing_receipt_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'filing_receipt is append-only';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.filing_receipt_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.filing_receipt_append_only() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

CREATE TRIGGER filing_receipt_no_mutation
    BEFORE UPDATE OR DELETE ON filing.filing_receipt
    FOR EACH ROW EXECUTE FUNCTION filing.filing_receipt_append_only();

-- +goose Down
DROP TRIGGER filing_receipt_no_mutation ON filing.filing_receipt;
DROP FUNCTION filing.filing_receipt_append_only();
DROP TABLE filing.filing_receipt;
DROP SEQUENCE filing.filing_receipt_reference_seq;
