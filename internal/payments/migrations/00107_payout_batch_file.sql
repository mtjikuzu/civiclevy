-- +goose Up
-- A prepared payout batch freezes the payment file it will be released with:
-- the bytes, SHA-256 digest, instruction count and control sum are stored
-- once and never change. Rows prepared before this migration carry no file.
ALTER TABLE payments.payout_batch
    ADD COLUMN file_bytes bytea,
    ADD COLUMN file_sha256 text,
    ADD COLUMN instruction_count integer,
    ADD COLUMN control_sum_minor bigint,
    ADD CONSTRAINT payout_batch_file_check CHECK (
        (file_bytes IS NULL AND file_sha256 IS NULL
         AND instruction_count IS NULL AND control_sum_minor IS NULL)
        OR (file_bytes IS NOT NULL AND octet_length(file_bytes) > 0
            AND file_sha256 IS NOT NULL AND file_sha256 ~ '^[0-9a-f]{64}$'
            AND instruction_count IS NOT NULL AND instruction_count > 0
            AND control_sum_minor IS NOT NULL AND control_sum_minor > 0
            AND control_sum_minor = total_minor)
    );

-- +goose StatementBegin
CREATE FUNCTION payments.guard_payout_batch_file() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.file_bytes IS DISTINCT FROM OLD.file_bytes
       OR NEW.file_sha256 IS DISTINCT FROM OLD.file_sha256
       OR NEW.instruction_count IS DISTINCT FROM OLD.instruction_count
       OR NEW.control_sum_minor IS DISTINCT FROM OLD.control_sum_minor THEN
        RAISE EXCEPTION 'a payout batch file and its digest are immutable';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER payout_batch_file_guard
    BEFORE UPDATE OF file_bytes, file_sha256, instruction_count, control_sum_minor
    ON payments.payout_batch
    FOR EACH ROW EXECUTE FUNCTION payments.guard_payout_batch_file();

ALTER FUNCTION payments.guard_payout_batch_file() OWNER TO civiclevy_owner;
REVOKE ALL ON FUNCTION payments.guard_payout_batch_file()
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT EXECUTE ON FUNCTION payments.guard_payout_batch_file()
    TO civiclevy_payments_runtime;

-- +goose Down
DROP TRIGGER payout_batch_file_guard ON payments.payout_batch;
DROP FUNCTION payments.guard_payout_batch_file();
ALTER TABLE payments.payout_batch
    DROP CONSTRAINT payout_batch_file_check,
    DROP COLUMN control_sum_minor,
    DROP COLUMN instruction_count,
    DROP COLUMN file_sha256,
    DROP COLUMN file_bytes;
