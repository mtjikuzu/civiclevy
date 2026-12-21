-- +goose Up
CREATE TABLE entity_metadata_snapshot (
    application text NOT NULL,
    revision integer NOT NULL,
    lei text NOT NULL,
    legal_name text NOT NULL,
    direct_parent_lei text,
    ultimate_parent_lei text,
    refreshed_at timestamptz NOT NULL,
    PRIMARY KEY (application, revision),
    FOREIGN KEY (application, revision) REFERENCES party_application_version(application, revision)
);
CREATE INDEX entity_metadata_by_lei ON entity_metadata_snapshot (lei, refreshed_at);

-- +goose StatementBegin
CREATE FUNCTION reject_entity_metadata_mutation() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'entity_metadata_snapshot is append-only';
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER entity_metadata_no_mutation BEFORE UPDATE OR DELETE ON entity_metadata_snapshot
    FOR EACH ROW EXECUTE FUNCTION reject_entity_metadata_mutation();

-- +goose Down
DROP TABLE entity_metadata_snapshot;
DROP FUNCTION reject_entity_metadata_mutation();
