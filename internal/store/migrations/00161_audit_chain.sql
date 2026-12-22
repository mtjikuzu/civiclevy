-- +goose Up
-- Close the gap between taking the archive snapshot and installing triggers.
LOCK TABLE audit_record, history_record, mutation_audit IN SHARE ROW EXCLUSIVE MODE;

CREATE TABLE audit_link (
    position bigint PRIMARY KEY CHECK (position > 0),
    source text NOT NULL CHECK (source IN ('audit_record', 'history_record', 'mutation_audit')),
    source_id bigint NOT NULL,
    digest bytea NOT NULL CHECK (octet_length(digest) = 32),
    UNIQUE (source, source_id)
);

CREATE TRIGGER audit_link_immutable BEFORE UPDATE OR DELETE OR TRUNCATE ON audit_link
    FOR EACH STATEMENT EXECUTE FUNCTION reject_audit_record_mutation();

CREATE TABLE audit_head (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    position bigint NOT NULL CHECK (position >= 0),
    digest bytea NOT NULL CHECK (octet_length(digest) = 32)
);
INSERT INTO audit_head(position, digest) VALUES (0, decode(repeat('00', 32), 'hex'));

-- v1 canonical payload is a UTF-8 JSONB tuple of table name and complete row
-- (including identity). Pin timestamp and ciphertext output across sessions.
-- +goose StatementBegin
CREATE FUNCTION audit_payload(source text, entry anyelement) RETURNS bytea
    LANGUAGE sql STABLE
    SET timezone = 'UTC'
    SET bytea_output = 'hex'
    AS $$
    SELECT convert_to(jsonb_build_array(source, entry)::text, 'UTF8')
$$;
-- +goose StatementEnd

CREATE VIEW audit_source AS
    SELECT 'audit_record'::text AS source, id AS source_id, audit_payload('audit_record', a) AS payload FROM audit_record a
    UNION ALL
    SELECT 'history_record', id, audit_payload('history_record', h) FROM history_record h
    UNION ALL
    SELECT 'mutation_audit', id, audit_payload('mutation_audit', m) FROM mutation_audit m;

-- UPDATE serializes writers until commit. Neither the counter nor the digest
-- advances on rollback, even when an identity sequence has already advanced.
-- +goose StatementBegin
CREATE FUNCTION append_audit_link(kind text, entry_id bigint, payload bytea) RETURNS void
    LANGUAGE plpgsql AS $$
DECLARE
    tip audit_head%ROWTYPE;
BEGIN
    UPDATE audit_head
       SET position = position + 1,
           digest = sha256(digest || int8send(position + 1) || payload)
     WHERE singleton RETURNING singleton, position, digest INTO STRICT tip;
    INSERT INTO audit_link VALUES (tip.position, kind, entry_id, tip.digest);
END;
$$;
-- +goose StatementEnd

-- Historical commit order is unknown. Seal a deterministic prefix without
-- changing any original rows and retain its boundary separately.
-- +goose StatementBegin
DO $$
DECLARE
    item record;
BEGIN
    FOR item IN SELECT source, source_id, payload FROM audit_source ORDER BY source COLLATE "C", source_id LOOP
        PERFORM append_audit_link(item.source, item.source_id, item.payload);
    END LOOP;
END;
$$;
-- +goose StatementEnd

CREATE TABLE audit_checkpoint (LIKE audit_head INCLUDING ALL);
INSERT INTO audit_checkpoint (position, digest) SELECT position, digest FROM audit_head;
CREATE TRIGGER audit_checkpoint_immutable BEFORE UPDATE OR DELETE OR TRUNCATE ON audit_checkpoint
    FOR EACH STATEMENT EXECUTE FUNCTION reject_audit_record_mutation();

-- +goose StatementBegin
CREATE FUNCTION chain_audit_insert() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM append_audit_link(TG_TABLE_NAME, NEW.id, audit_payload(TG_TABLE_NAME, NEW));
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
-- Acquire the head only during commit. A service may await another
-- independently committing audit writer inside its own transaction.
CREATE CONSTRAINT TRIGGER chain_audit AFTER INSERT ON audit_record
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION chain_audit_insert();
CREATE CONSTRAINT TRIGGER chain_history AFTER INSERT ON history_record
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION chain_audit_insert();
CREATE CONSTRAINT TRIGGER chain_mutation AFTER INSERT ON mutation_audit
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION chain_audit_insert();

-- +goose Down
DROP TRIGGER chain_mutation ON mutation_audit;
DROP TRIGGER chain_history ON history_record;
DROP TRIGGER chain_audit ON audit_record;
DROP FUNCTION chain_audit_insert();
DROP TABLE audit_checkpoint;
DROP FUNCTION append_audit_link(text, bigint, bytea);
DROP VIEW audit_source;
DROP FUNCTION audit_payload(text, anyelement);
DROP TABLE audit_head, audit_link;
