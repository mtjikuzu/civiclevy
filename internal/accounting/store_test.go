package accounting_test

import (
	"io/fs"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestAccountingMigrations(t *testing.T) {
	t.Parallel()
	entries, err := fs.ReadDir(accounting.Migrations(), ".")
	if err != nil {
		t.Fatalf("read accounting migrations: %v", err)
	}
	want := []string{
		"00001_accounting_schema_roles.sql",
		"00002_accounting_journal.sql",
		"00003_accounting_outbox.sql",
	}
	if len(entries) != len(want) {
		t.Fatalf("accounting migrations = %v, want %v", entries, want)
	}
	for i, entry := range entries {
		if entry.Name() != want[i] {
			t.Fatalf("accounting migration %d = %q, want %q", i, entry.Name(), want[i])
		}
	}
	if accounting.Schema != "accounting" || accounting.RuntimeRole != "civiclevy_accounting_runtime" ||
		accounting.VersionTable != "accounting.goose_db_version" {
		t.Fatalf("accounting constants = %q/%q/%q",
			accounting.Schema, accounting.RuntimeRole, accounting.VersionTable)
	}
}

// Start with the simulation's configuration, before Accounting has core access.
func TestAccountingTakesOverVersionThreeWithoutReplayingMigrations(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	url := storetest.MigratedURL(t)
	before := simulatedMigrationHistory(t, url)

	st, err := accounting.OpenStore(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	for range 2 {
		if err := st.Init(ctx); err != nil {
			t.Fatal(err)
		}
		if version, err := st.SchemaVersion(ctx); err != nil || version != 3 {
			t.Fatalf("Accounting version = %d, %v, want 3", version, err)
		}
		if after := migrationHistory(t, st); after != before {
			t.Fatalf("Accounting migration history changed from %s to %s", before, after)
		}
		var canRead bool
		if err := st.QueryRow(ctx, "SELECT has_schema_privilege('core', 'USAGE')").Scan(&canRead); err != nil || !canRead {
			t.Fatalf("Accounting core access = %t, %v", canRead, err)
		}
	}
}

func simulatedMigrationHistory(t *testing.T, url string) string {
	t.Helper()
	ctx := t.Context()
	legacy, err := store.New(ctx, url,
		store.WithSchema("accounting"),
		store.WithRuntimeRole("civiclevy_accounting_runtime"),
		store.WithVersionTable("accounting.goose_db_version"),
		store.WithMigrations(accounting.Migrations()),
		store.WithSchemaBootstrap("accounting"),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	if err := legacy.Init(ctx); err != nil {
		t.Fatal(err)
	}
	return migrationHistory(t, legacy)
}

func migrationHistory(t *testing.T, st *store.Store) string {
	t.Helper()
	var history string
	err := st.QueryRow(t.Context(), `SELECT json_agg(v ORDER BY id)::text FROM accounting.goose_db_version v`).Scan(&history)
	if err != nil {
		t.Fatal(err)
	}
	return history
}
