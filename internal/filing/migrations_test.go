package filing_test

import (
	"io/fs"
	"strings"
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
	var schema, inbox, view bool
	for _, entry := range entries {
		switch {
		case entry.Name() == "00001_filing_schema_roles.sql":
			schema = true
		case strings.HasSuffix(entry.Name(), "_filing_inbox_event.sql"):
			inbox = true
		case strings.HasSuffix(entry.Name(), "_registration_view.sql"):
			view = true
		}
	}
	if len(entries) < 3 || !schema || !inbox || !view {
		t.Fatalf("Filing migrations = %v, want schema, inbox event and registration view migrations", entries)
	}
}
