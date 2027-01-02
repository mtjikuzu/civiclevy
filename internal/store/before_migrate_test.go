package store_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func probeMigrations() fstest.MapFS {
	return fstest.MapFS{"00001_before_migrate_probe.sql": &fstest.MapFile{Data: []byte(
		"-- +goose Up\nCREATE TABLE before_migrate_probe (id integer);\n-- +goose Down\nDROP TABLE before_migrate_probe;\n")}}
}

func TestBeforeMigrateRunsBeforeAnyMigrationAndOnEveryInit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var sawTable []bool
	check := func(ctx context.Context, db *sql.DB) error {
		var exists bool
		err := db.QueryRowContext(ctx, `SELECT to_regclass('before_migrate_probe') IS NOT NULL`).Scan(&exists)
		sawTable = append(sawTable, exists)
		return err
	}
	st, err := store.New(ctx, integrationURL(t), store.WithMigrations(probeMigrations()),
		store.WithoutRuntimeRole(), store.WithBeforeMigrate(check))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	for range 2 {
		if err := st.Init(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(sawTable) != 2 || sawTable[0] || !sawTable[1] {
		t.Fatalf("the check saw the migrated table %v, want [false true]", sawTable)
	}
}

func TestBeforeMigrateRefusalStopsInitBeforeMigrating(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	refusal := errors.New("data blocks the upgrade")
	st, err := store.New(ctx, integrationURL(t), store.WithMigrations(probeMigrations()),
		store.WithoutRuntimeRole(),
		store.WithBeforeMigrate(func(context.Context, *sql.DB) error { return refusal }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	err = st.Init(ctx)
	if !errors.Is(err, refusal) || !strings.Contains(err.Error(), "upgrade check") {
		t.Fatalf("Init = %v, want the check's refusal", err)
	}
	var exists bool
	if err := st.QueryRow(ctx, `SELECT to_regclass('before_migrate_probe') IS NOT NULL`).Scan(&exists); err != nil || exists {
		t.Fatalf("a refused Init still migrated: exists=%v, %v", exists, err)
	}
}
