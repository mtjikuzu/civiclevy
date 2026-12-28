-- +goose Up
-- Collapse each audit chain append into one statement and encode the row
-- payload directly in the trigger. The serialised chain order, digest input
-- bytes and row contents are unchanged; each committed audit row issues fewer
-- statements and function calls.

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION core.append_audit_link(kind text, entry_id bigint, payload bytea) RETURNS void
    LANGUAGE plpgsql AS $$
DECLARE
    linked_position bigint;
    linked_digest bytea;
BEGIN
    WITH updated AS (
        UPDATE core.audit_head
           SET position = position + 1,
               digest = sha256(digest || int8send(position + 1) || payload)
         WHERE singleton
        RETURNING position, digest
    )
    INSERT INTO core.audit_link
    SELECT updated.position, kind, entry_id, updated.digest FROM updated
    RETURNING position, digest INTO linked_position, linked_digest;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'audit head is missing';
    END IF;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION core.chain_audit_insert() RETURNS trigger
    LANGUAGE plpgsql
    SET timezone = 'UTC'
    SET bytea_output = 'hex'
    AS $$
DECLARE
    payload bytea;
    linked_position bigint;
    linked_digest bytea;
BEGIN
    payload := convert_to(jsonb_build_array(TG_TABLE_NAME, NEW)::text, 'UTF8');
    WITH updated AS (
        UPDATE core.audit_head
           SET position = position + 1,
               digest = sha256(digest || int8send(position + 1) || payload)
         WHERE singleton
        RETURNING position, digest
    )
    INSERT INTO core.audit_link
    SELECT updated.position, TG_TABLE_NAME, NEW.id, updated.digest FROM updated
    RETURNING position, digest INTO linked_position, linked_digest;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'audit head is missing';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION core.append_audit_link(kind text, entry_id bigint, payload bytea) RETURNS void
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
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION core.chain_audit_insert() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM append_audit_link(TG_TABLE_NAME, NEW.id, audit_payload(TG_TABLE_NAME, NEW));
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
