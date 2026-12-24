package filing_test

import (
	"io/fs"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

func TestFilingMigrationsEmbedSchemaConstants(t *testing.T) {
	t.Parallel()
	if filing.Schema != "filing" || filing.RuntimeRole != "civiclevy_filing_runtime" ||
		filing.VersionTable != "filing.goose_db_version" {
		t.Fatalf("Filing constants = %q/%q/%q",
			filing.Schema, filing.RuntimeRole, filing.VersionTable)
	}
	entries, err := fs.ReadDir(filing.Migrations(), ".")
	if err != nil {
		t.Fatalf("read Filing migrations: %v", err)
	}
	if len(entries) != 2 ||
		entries[0].Name() != "00001_filing_schema_roles.sql" ||
		entries[1].Name() != "00002_core_schema_access.sql" {
		t.Fatalf("Filing migrations = %v, want schema and roles then core access", entries)
	}
}
