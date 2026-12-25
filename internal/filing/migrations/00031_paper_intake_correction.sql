-- +goose Up
-- A signed receipt keeps its signed facts but may be revoked once when an
-- approved intake correction replaces it. The Filing runtime may set
-- revoked_at only, and the trigger rejects every other update and delete.
GRANT UPDATE (revoked_at) ON filing.filing_receipt TO civiclevy_filing_runtime;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION filing.filing_receipt_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF TG_OP = 'UPDATE'
       AND OLD.revoked_at IS NULL
       AND NEW.revoked_at IS NOT NULL
       AND NEW.reference IS NOT DISTINCT FROM OLD.reference
       AND NEW."return" IS NOT DISTINCT FROM OLD."return"
       AND NEW.version_no IS NOT DISTINCT FROM OLD.version_no
       AND NEW.kind IS NOT DISTINCT FROM OLD.kind
       AND NEW.serial IS NOT DISTINCT FROM OLD.serial
       AND NEW.digest IS NOT DISTINCT FROM OLD.digest
       AND NEW.issued_at IS NOT DISTINCT FROM OLD.issued_at
       AND NEW.credential_reference IS NOT DISTINCT FROM OLD.credential_reference
       AND NEW.credential IS NOT DISTINCT FROM OLD.credential
       AND NEW.print_count IS NOT DISTINCT FROM OLD.print_count THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'filing_receipt is append-only';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.filing_receipt_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.filing_receipt_append_only() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;

-- An attachment-only correction creates a replacement document without
-- issuing a new receipt, so two document rows may point at the one unchanged
-- receipt while the original is corrected.
ALTER TABLE filing.paper_document DROP CONSTRAINT paper_document_receipt_key;
ALTER TABLE filing.paper_document
    ADD COLUMN attachments jsonb NOT NULL DEFAULT '[]'::jsonb
        CHECK (jsonb_typeof(attachments) = 'array');

-- +goose Down
ALTER TABLE filing.paper_document DROP COLUMN attachments;
ALTER TABLE filing.paper_document
    ADD CONSTRAINT paper_document_receipt_key UNIQUE (receipt);
REVOKE UPDATE (revoked_at) ON filing.filing_receipt FROM civiclevy_filing_runtime;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION filing.filing_receipt_append_only() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    RAISE EXCEPTION 'filing_receipt is append-only';
END;
$$;
-- +goose StatementEnd
ALTER FUNCTION filing.filing_receipt_append_only() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION filing.filing_receipt_append_only() FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
