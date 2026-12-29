-- +goose Up
-- Only the encrypted document and two domain-separated indexes persist.
CREATE TABLE payments.tourist_claim (
    reference                 text        PRIMARY KEY CHECK (length(btrim(reference)) > 0),
    state                     text        NOT NULL CHECK (state IN ('issued')),
    traveller_document_cipher bytea       NOT NULL CHECK (octet_length(traveller_document_cipher) > 0),
    traveller_document_index  text        NOT NULL CHECK (length(btrim(traveller_document_index)) > 0),
    planned_departure         date        NOT NULL,
    payout_mode               text        NOT NULL CHECK (length(btrim(payout_mode)) > 0),
    verification_code_hash    text        NOT NULL CHECK (length(btrim(verification_code_hash)) > 0),
    invoice_count             integer     NOT NULL CHECK (invoice_count > 0),
    currency                  text        NOT NULL CHECK (length(btrim(currency)) > 0),
    fractional_digits         integer     NOT NULL CHECK (fractional_digits >= 0),
    pack_version              text        NOT NULL CHECK (length(btrim(pack_version)) > 0),
    issued_at                 timestamptz NOT NULL,
    revision                  integer     NOT NULL DEFAULT 1 CHECK (revision >= 1)
);

CREATE INDEX tourist_claim_document_idx
    ON payments.tourist_claim (traveller_document_index);

-- The invoice key spans all claims, regardless of who recorded the sale.
CREATE TABLE payments.tourist_invoice (
    claim               text    NOT NULL REFERENCES payments.tourist_claim(reference),
    line_number         integer NOT NULL CHECK (line_number >= 1),
    seller_registration text    NOT NULL CHECK (length(btrim(seller_registration)) > 0),
    invoice_number      text    NOT NULL CHECK (length(btrim(invoice_number)) > 0),
    invoice_day         date    NOT NULL,
    spend_minor         bigint  NOT NULL CHECK (spend_minor > 0),
    vat_minor           bigint  NOT NULL CHECK (vat_minor >= 0),
    PRIMARY KEY (claim, line_number),
    CONSTRAINT tourist_invoice_claimed_once
        UNIQUE (seller_registration, invoice_number, invoice_day)
);

-- +goose StatementBegin
CREATE FUNCTION payments.tourist_invoice_immutable() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    -- All positions up to invoice_count are filled at issue. The primary
    -- key protects occupied positions and this guard prevents appends.
    IF TG_OP = 'INSERT' AND NEW.line_number <= (
        SELECT invoice_count FROM payments.tourist_claim WHERE reference = NEW.claim
    ) THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'tourist invoice lines cannot change after issue';
END;
$$;
-- +goose StatementEnd

ALTER FUNCTION payments.tourist_invoice_immutable() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION payments.tourist_invoice_immutable()
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT EXECUTE ON FUNCTION payments.tourist_invoice_immutable() TO civiclevy_payments_runtime;

CREATE TRIGGER tourist_invoice_immutable_trigger
    BEFORE INSERT OR UPDATE OR DELETE ON payments.tourist_invoice
    FOR EACH ROW EXECUTE FUNCTION payments.tourist_invoice_immutable();

ALTER TABLE payments.tourist_claim OWNER TO civiclevy_owner;
ALTER TABLE payments.tourist_invoice OWNER TO civiclevy_owner;
REVOKE ALL ON payments.tourist_claim, payments.tourist_invoice FROM PUBLIC, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.tourist_claim, payments.tourist_invoice TO civiclevy_payments_runtime;

-- +goose Down
DROP TRIGGER tourist_invoice_immutable_trigger ON payments.tourist_invoice;
DROP FUNCTION payments.tourist_invoice_immutable();
DROP TABLE payments.tourist_invoice;
DROP TABLE payments.tourist_claim;
