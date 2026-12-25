package wiring

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestStoresReadyReportsMissingStores(t *testing.T) {
	t.Parallel()
	for _, stores := range []*Stores{nil, {}} {
		err := stores.Ready(context.Background())
		if err == nil ||
			!strings.Contains(err.Error(), "registry store is not configured") ||
			!strings.Contains(err.Error(), "filing store is not configured") {
			t.Fatalf("nil stores Ready = %v, want both configuration errors", err)
		}
		stores.Close()
	}
}

func TestBuildAcceptsFilingStore(t *testing.T) {
	t.Parallel()
	_, st, filingStore := openModuleStores(t)
	c, pack := wiringPack(t)
	env := fullEnvironment(t)
	services, err := Build(st, pack, c, func(key string) string { return env[key] },
		slog.New(slog.DiscardHandler), WithFilingStore(filingStore))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if services.FilingStore != filingStore {
		t.Fatal("Build did not retain the supplied Filing store")
	}
	if len(Routes(pack, services)) == 0 {
		t.Fatal("Routes returned no handler options with the Filing store")
	}
}

func TestOpenFilingStoreSessionAndStoresLifecycle(t *testing.T) {
	t.Parallel()
	dbURL := storetest.URL(t)
	ctx := t.Context()
	registry, err := store.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("open registry store: %v", err)
	}
	filingStore, err := OpenFilingStore(ctx, dbURL)
	if err != nil {
		registry.Close()
		t.Fatalf("open Filing store: %v", err)
	}
	stores := &Stores{Registry: registry, Filing: filingStore}
	if err := registry.Init(ctx); err != nil {
		stores.Close()
		t.Fatalf("apply registry migrations: %v", err)
	}
	if err := filingStore.Init(ctx); err != nil {
		stores.Close()
		t.Fatalf("apply Filing migrations: %v", err)
	}
	if err := stores.Ready(ctx); err != nil {
		stores.Close()
		t.Fatalf("both stores ready: %v", err)
	}
	var currentUser, schema, path string
	if err := filingStore.QueryRow(ctx,
		`SELECT current_user, current_schema(), current_setting('search_path')`,
	).Scan(&currentUser, &schema, &path); err != nil {
		stores.Close()
		t.Fatalf("Filing session identity: %v", err)
	}
	if currentUser != "civiclevy_filing_runtime" || schema != "filing" || path != "filing, core" {
		stores.Close()
		t.Fatalf("Filing session = %s/%s/%s", currentUser, schema, path)
	}
	stores.Close()
	err = stores.Ready(ctx)
	if err == nil ||
		!strings.Contains(err.Error(), "registry:") ||
		!strings.Contains(err.Error(), "filing:") {
		t.Fatalf("closed stores Ready = %v, want both module errors", err)
	}
}
