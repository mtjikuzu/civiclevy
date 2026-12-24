package store_test

import (
	"testing"
	"testing/fstest"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestModuleStoreUsesConfiguredSchemaAndVersionTable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbURL := integrationURL(t)
	registry := newTestStore(t, dbURL)
	if err := registry.Init(ctx); err != nil {
		t.Fatalf("Init registry schema: %v", err)
	}
	migrations := fstest.MapFS{
		"00001_marker.sql": &fstest.MapFile{Data: []byte(`-- +goose Up
CREATE TABLE marker (id bigint PRIMARY KEY, note text NOT NULL);
-- +goose Down
DROP TABLE marker;
`)},
	}
	module, err := store.New(ctx, dbURL,
		store.WithSchema("filing"),
		store.WithVersionTable("filing.goose_db_version"),
		store.WithFilingSchemaBootstrap(),
		store.WithMigrations(migrations),
		store.WithoutRuntimeRole(),
	)
	if err != nil {
		t.Fatalf("New module store: %v", err)
	}
	t.Cleanup(module.Close)
	if err := module.Init(ctx); err != nil {
		t.Fatalf("Init module store: %v", err)
	}
	if err := module.Init(ctx); err != nil {
		t.Fatalf("second Init module store: %v", err)
	}
	if err := module.Ready(ctx); err != nil {
		t.Fatalf("module Ready: %v", err)
	}
	if version, err := module.SchemaVersion(ctx); err != nil || version != 1 {
		t.Fatalf("module SchemaVersion = %d, %v; want 1", version, err)
	}
	var currentSchema string
	if err := module.QueryRow(ctx, "SELECT current_schema()").Scan(&currentSchema); err != nil {
		t.Fatalf("module current_schema: %v", err)
	}
	if currentSchema != "filing" {
		t.Fatalf("module current_schema = %q, want filing", currentSchema)
	}
	if _, err := module.Exec(ctx, "INSERT INTO marker (id, note) VALUES (1, 'module')"); err != nil {
		t.Fatalf("module migration table write: %v", err)
	}
}
