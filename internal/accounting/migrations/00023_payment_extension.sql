-- +goose Up
CREATE TABLE accounting.payment_extension (
    liability_id bigint NOT NULL REFERENCES accounting.liability(id),
    sequence smallint NOT NULL CHECK (sequence IN (1, 2)),
    due_on date NOT NULL,
    request_id bigint NOT NULL UNIQUE REFERENCES accounting.request(id),
    PRIMARY KEY (liability_id, sequence)
);

CREATE UNIQUE INDEX one_open_payment_extension
    ON accounting.request ((payload->>'liability_reference'))
    WHERE kind='payment_extension' AND state IN ('draft','pending_approval','sent_back','approved');

-- A grant belongs to the approved request for this liability. It must
-- follow the previous grant and advance the current date.
-- +goose StatementBegin
CREATE FUNCTION accounting.guard_payment_extension() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (
        SELECT FROM accounting.request r JOIN accounting.liability l
            ON l.liability_reference=r.payload->>'liability_reference'
        WHERE r.id=NEW.request_id AND r.kind='payment_extension' AND r.state='approved'
            AND l.id=NEW.liability_id AND r.payload->>'sequence'=NEW.sequence::text
            AND (r.payload->>'due_on')::date=NEW.due_on
    ) OR (NEW.sequence=2 AND NOT EXISTS (
        SELECT FROM accounting.payment_extension WHERE liability_id=NEW.liability_id
            AND sequence=1 AND due_on<NEW.due_on
    )) OR NOT coalesce(NEW.due_on > (
        SELECT due_on FROM accounting.liability_due_date WHERE liability_id=NEW.liability_id
        ORDER BY recorded_at DESC,id DESC LIMIT 1
    ), false) THEN
        RAISE EXCEPTION 'invalid payment extension' USING ERRCODE='check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER payment_extension_guard BEFORE INSERT ON accounting.payment_extension
    FOR EACH ROW EXECUTE FUNCTION accounting.guard_payment_extension();
CREATE TRIGGER payment_extension_append_only BEFORE UPDATE OR DELETE ON accounting.payment_extension
    FOR EACH ROW EXECUTE FUNCTION accounting.reject_journal_mutation();

ALTER TABLE accounting.payment_extension OWNER TO civiclevy_owner;
ALTER FUNCTION accounting.guard_payment_extension() OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.payment_extension FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
REVOKE ALL ON FUNCTION accounting.guard_payment_extension() FROM PUBLIC, civiclevy_runtime;
GRANT SELECT, INSERT ON accounting.payment_extension TO civiclevy_accounting_runtime;

-- +goose Down
DROP INDEX accounting.one_open_payment_extension;
DROP TABLE accounting.payment_extension;
DROP FUNCTION accounting.guard_payment_extension();
