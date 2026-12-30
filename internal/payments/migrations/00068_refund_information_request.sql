-- +goose Up
-- Refund officers ask claimants for evidence. Each request owns one pause row
-- on the claim clock and closes once when the claimant answers with an
-- evidence digest. Rows are insert-only except that one-way response closure.
CREATE TABLE payments.refund_information_request (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    claim_reference text NOT NULL REFERENCES payments.refund_claim(reference),
    request_number integer NOT NULL CHECK (request_number > 0),
    description text NOT NULL CHECK (length(btrim(description)) > 0),
    pause_id bigint NOT NULL REFERENCES payments.refund_clock_pause(id),
    requested_at timestamptz NOT NULL,
    requested_by text NOT NULL CHECK (length(btrim(requested_by)) > 0),
    pack_version text NOT NULL CHECK (length(btrim(pack_version)) > 0),
    evidence_sha256 text
        CHECK (evidence_sha256 IS NULL OR evidence_sha256 ~ '^[0-9a-f]{64}$'),
    responded_at timestamptz,
    responded_by text CHECK (responded_by IS NULL OR length(btrim(responded_by)) > 0),
    CONSTRAINT refund_information_request_number_key UNIQUE (claim_reference, request_number),
    CONSTRAINT refund_information_request_response_check
        CHECK ((responded_at IS NULL AND evidence_sha256 IS NULL AND responded_by IS NULL)
            OR (responded_at IS NOT NULL AND evidence_sha256 IS NOT NULL AND responded_by IS NOT NULL)),
    CONSTRAINT refund_information_request_response_order
        CHECK (responded_at IS NULL OR responded_at >= requested_at)
);

CREATE UNIQUE INDEX refund_information_request_open_idx
    ON payments.refund_information_request (claim_reference)
    WHERE responded_at IS NULL;
CREATE INDEX refund_information_request_claim_idx
    ON payments.refund_information_request (claim_reference, request_number);

-- +goose StatementBegin
CREATE FUNCTION payments.refund_information_request_immutable() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'refund_information_request rows cannot be deleted';
    END IF;
    IF OLD.responded_at IS NOT NULL THEN
        RAISE EXCEPTION 'a responded refund_information_request is immutable';
    END IF;
    IF NEW.responded_at IS NULL
       OR NEW.claim_reference IS DISTINCT FROM OLD.claim_reference
       OR NEW.request_number IS DISTINCT FROM OLD.request_number
       OR NEW.description IS DISTINCT FROM OLD.description
       OR NEW.pause_id IS DISTINCT FROM OLD.pause_id
       OR NEW.requested_at IS DISTINCT FROM OLD.requested_at
       OR NEW.requested_by IS DISTINCT FROM OLD.requested_by
       OR NEW.pack_version IS DISTINCT FROM OLD.pack_version THEN
        RAISE EXCEPTION 'a refund_information_request may only record its response once';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

ALTER FUNCTION payments.refund_information_request_immutable() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION payments.refund_information_request_immutable()
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT EXECUTE ON FUNCTION payments.refund_information_request_immutable()
    TO civiclevy_payments_runtime;

CREATE TRIGGER refund_information_request_immutable_trigger
    BEFORE UPDATE OR DELETE ON payments.refund_information_request
    FOR EACH ROW EXECUTE FUNCTION payments.refund_information_request_immutable();

ALTER TABLE payments.refund_information_request OWNER TO civiclevy_owner;
REVOKE ALL ON payments.refund_information_request
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.refund_information_request TO civiclevy_payments_runtime;
GRANT UPDATE (evidence_sha256, responded_at, responded_by)
    ON payments.refund_information_request TO civiclevy_payments_runtime;
GRANT USAGE, SELECT ON SEQUENCE payments.refund_information_request_id_seq
    TO civiclevy_payments_runtime;

-- +goose Down
DROP TRIGGER refund_information_request_immutable_trigger ON payments.refund_information_request;
DROP FUNCTION payments.refund_information_request_immutable();
DROP TABLE payments.refund_information_request;
