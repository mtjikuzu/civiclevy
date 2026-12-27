package store_test

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const balanceSnapshotTable = "registry.registration_balance_snapshot"

func TestBalanceSnapshotTableIsGoneFromTheSchema(t *testing.T) {
	t.Parallel()
	assertTableExists(t, storetest.New(t), balanceSnapshotTable, false)
}

func TestBalanceSnapshotMigrationDownRestoresAndUpDropsTheTable(t *testing.T) {
	t.Parallel()
	st := storetest.NewAdmin(t)
	data, err := fs.ReadFile(defaultMigrations, "00206_drop_registration_balance_snapshot.sql")
	if err != nil {
		t.Fatalf("read migration 206: %v", err)
	}
	parts := strings.SplitN(string(data), "-- +goose Down", 2)
	if len(parts) != 2 {
		t.Fatal("migration 206 has no down section")
	}
	if _, err := st.Exec(t.Context(), parts[1]); err != nil {
		t.Fatalf("execute down migration: %v", err)
	}
	assertTableExists(t, st, balanceSnapshotTable, true)
	up := strings.SplitN(parts[0], "-- +goose Up", 2)
	if len(up) != 2 {
		t.Fatal("migration 206 has no up section")
	}
	if _, err := st.Exec(t.Context(), up[1]); err != nil {
		t.Fatalf("execute up migration: %v", err)
	}
	assertTableExists(t, st, balanceSnapshotTable, false)
}
