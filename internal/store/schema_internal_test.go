package store

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestCatalogRaceClassification(t *testing.T) {
	t.Parallel()
	if isCatalogRace(nil) || isCatalogRace(errors.New("plain error")) {
		t.Fatal("non-PostgreSQL error classified as catalog race")
	}
	for _, code := range []string{"23505", "42P06", "40001", "40P01", "XX000"} {
		if !isCatalogRace(&pgconn.PgError{Code: code}) {
			t.Fatalf("SQLSTATE %s not classified as catalog race", code)
		}
	}
	if isCatalogRace(&pgconn.PgError{Code: "42501"}) {
		t.Fatal("permission denied classified as catalog race")
	}
}

func TestModuleStoreOptions(t *testing.T) {
	t.Parallel()
	var cfg storeConfig
	WithSchema("filing")(&cfg)
	WithRuntimeRole("civiclevy_filing_runtime")(&cfg)
	WithVersionTable("filing.goose_db_version")(&cfg)
	WithSchemaOwner("civiclevy_owner")(&cfg)
	if cfg.schema != "filing" || cfg.runtimeRole != "civiclevy_filing_runtime" ||
		cfg.versionTable != "filing.goose_db_version" || cfg.schemaOwner != "civiclevy_owner" {
		t.Fatalf("module options = %+v", cfg)
	}
}
