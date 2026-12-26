package store_test

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

var retiredSimulatedFilingTables = []string{
	"year_end_filing_instruction",
	"filing_registration_start",
	"filing_back_period",
	"filing_schedule_projection",
}

var registryFilingTables = []string{
	"filing_instruction",
	"deregistration_filing_instruction",
	"filing_frequency_instruction",
	"filing_signal",
}

func TestF3nSimulatedFilingTablesAreGoneFromTheSchema(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	for _, table := range retiredSimulatedFilingTables {
		assertTableExists(t, st, "registry."+table, false)
	}
	for _, table := range registryFilingTables {
		assertTableExists(t, st, "registry."+table, true)
	}
}

func TestF3nMigrationDownRestoresAndUpDropsRetiredTables(t *testing.T) {
	t.Parallel()
	st := storetest.NewAdmin(t)
	data, err := fs.ReadFile(defaultMigrations, "00204_drop_simulated_filing_tables.sql")
	if err != nil {
		t.Fatalf("read migration 204: %v", err)
	}
	parts := strings.SplitN(string(data), "-- +goose Down", 2)
	if len(parts) != 2 {
		t.Fatal("migration 204 has no down section")
	}
	if _, err := st.Exec(t.Context(), parts[1]); err != nil {
		t.Fatalf("execute down migration: %v", err)
	}
	for _, table := range retiredSimulatedFilingTables {
		assertTableExists(t, st, "registry."+table, true)
	}
	up := strings.SplitN(parts[0], "-- +goose Up", 2)
	if len(up) != 2 {
		t.Fatal("migration 204 has no up section")
	}
	if _, err := st.Exec(t.Context(), up[1]); err != nil {
		t.Fatalf("execute up migration: %v", err)
	}
	for _, table := range retiredSimulatedFilingTables {
		assertTableExists(t, st, "registry."+table, false)
	}
}

func assertTableExists(t *testing.T, st *store.Store, qualified string, want bool) {
	t.Helper()
	var exists bool
	if err := st.QueryRow(t.Context(),
		`SELECT to_regclass($1) IS NOT NULL`, qualified).Scan(&exists); err != nil {
		t.Fatalf("check table %s: %v", qualified, err)
	}
	if exists != want {
		t.Fatalf("table %s exists = %v, want %v", qualified, exists, want)
	}
}
