package store

import (
	"context"
	"errors"
	"strings"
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

func TestCatalogRetryConvergesAndStops(t *testing.T) {
	t.Parallel()
	race := &pgconn.PgError{Code: "XX000"}
	denied := &pgconn.PgError{Code: "42501"}
	tests := []struct {
		name     string
		attempts int
		run      func(context.Context) error
		wantErr  string
	}{
		{
			name:     "immediate success",
			attempts: 1,
			run:      func(context.Context) error { return nil },
		},
		{
			name:     "retries then succeeds",
			attempts: 3,
			run: func() func(context.Context) error {
				calls := 0
				return func(context.Context) error {
					calls++
					if calls == 1 {
						return race
					}
					return nil
				}
			}(),
		},
		{
			name:     "non-catalog error stops",
			attempts: 3,
			run:      func(context.Context) error { return denied },
			wantErr:  "42501",
		},
		{
			name:     "exhausts attempts",
			attempts: 1,
			run:      func(context.Context) error { return race },
			wantErr:  "after retries",
		},
	}
	for _, tc := range tests {
		err := retryCatalog(context.Background(), tc.attempts, tc.run)
		if tc.wantErr == "" && err != nil {
			t.Fatalf("%s: retryCatalog = %v, want nil", tc.name, err)
		}
		if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
			t.Fatalf("%s: retryCatalog = %v, want error containing %q", tc.name, err, tc.wantErr)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := retryCatalog(ctx, 2, func(context.Context) error { return race }); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled retryCatalog = %v, want context.Canceled", err)
	}
}

func TestModuleStoreOptions(t *testing.T) {
	t.Parallel()
	var cfg storeConfig
	WithSchema("filing")(&cfg)
	WithRuntimeRole("civiclevy_filing_runtime")(&cfg)
	WithVersionTable("filing.goose_db_version")(&cfg)
	WithFilingSchemaBootstrap()(&cfg)
	if cfg.schema != "filing" || cfg.runtimeRole != "civiclevy_filing_runtime" ||
		cfg.versionTable != "filing.goose_db_version" || cfg.bootstrapSchema != "filing" {
		t.Fatalf("module options = %+v", cfg)
	}
	WithSchemaBootstrap("accounting")(&cfg)
	if cfg.bootstrapSchema != "accounting" {
		t.Fatalf("generic schema bootstrap = %q, want accounting", cfg.bootstrapSchema)
	}
}
