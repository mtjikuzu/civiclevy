package main

import (
	"context"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

func runServiceOnce(t *testing.T, dbURL string) {
	t.Helper()
	l := listenLocal(t)
	getenv := func(key string) string {
		if key == "DATABASE_URL" {
			return dbURL
		}
		return ""
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() {
		errc <- runWithListener(ctx, getenv, io.Discard, l)
	}()
	waitForServiceReady(t, "http://"+l.Addr().String()+"/readyz")
	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("runWithListener = %v, want nil after cancellation", err)
	}
}

// waitForServiceReady allows a fresh database's first startup to finish all
// migrations while sibling packages run their own database tests in parallel.
func waitForServiceReady(t *testing.T, url string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	client := &http.Client{Timeout: time.Second}
	var last string
	for ctx.Err() == nil {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
		if err != nil {
			t.Fatalf("build readiness request: %v", err)
		}
		resp, err := client.Do(req)
		if err != nil {
			last = err.Error()
		} else {
			body, readErr := io.ReadAll(resp.Body)
			closeErr := resp.Body.Close()
			if readErr != nil || closeErr != nil {
				t.Fatalf("read readiness response: %v / %v", readErr, closeErr)
			}
			if resp.StatusCode == http.StatusOK {
				return
			}
			last = resp.Status + ": " + string(body)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("service at %s did not become ready: %s", url, last)
}

func migrationVersion(t *testing.T, fsys fs.FS) int64 {
	t.Helper()
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		t.Fatalf("read migrations: %v", err)
	}
	return maxMigrationVersion(t, entries)
}

func maxMigrationVersion(t *testing.T, entries []fs.DirEntry) int64 {
	t.Helper()
	var latest int64
	for _, entry := range entries {
		prefix, _, _ := strings.Cut(entry.Name(), "_")
		version, err := strconv.ParseInt(prefix, 10, 64)
		if err != nil {
			t.Fatalf("parse migration %s: %v", entry.Name(), err)
		}
		if version > latest {
			latest = version
		}
	}
	return latest
}

func connectAdmin(t *testing.T, dbURL string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), dbURL)
	if err != nil {
		t.Fatalf("connect admin database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func gooseRows(t *testing.T, conn *pgx.Conn, table string) (rows, version int64) {
	t.Helper()
	if err := conn.QueryRow(t.Context(),
		"SELECT count(*), coalesce(max(version_id), 0) FROM "+table,
	).Scan(&rows, &version); err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	return rows, version
}

func TestFreshDatabaseRestartAppliesBothMigrationSetsOnceAndReady(t *testing.T) {
	t.Parallel()
	dbURL := storetest.URL(t)
	admin := connectAdmin(t, dbURL)
	var blank bool
	if err := admin.QueryRow(t.Context(), `
		SELECT to_regclass('registry.taxpayer') IS NULL
		   AND to_regclass('filing.marker') IS NULL
		   AND NOT EXISTS (
		       SELECT 1 FROM pg_namespace WHERE nspname IN ('registry', 'filing')
		   )`).Scan(&blank); err != nil {
		t.Fatalf("check fresh database: %v", err)
	}
	if !blank {
		t.Fatal("fresh test database already has module schemas")
	}

	runServiceOnce(t, dbURL)
	registryRows, registryVersion := gooseRows(t, admin, "registry.goose_db_version")
	filingRows, filingVersion := gooseRows(t, admin, "filing.goose_db_version")
	registryEntries, err := os.ReadDir("../../internal/store/migrations")
	if err != nil {
		t.Fatalf("read registry migrations: %v", err)
	}
	wantRegistry := maxMigrationVersion(t, registryEntries)
	wantFiling := migrationVersion(t, filing.Migrations())
	if registryVersion != wantRegistry || filingVersion != wantFiling {
		t.Fatalf("versions after first start = registry %d, filing %d; want %d, %d",
			registryVersion, filingVersion, wantRegistry, wantFiling)
	}

	registryRuntime, err := store.New(t.Context(), dbURL)
	if err != nil {
		t.Fatalf("open registry store: %v", err)
	}
	filingRuntime, err := wiring.OpenFilingStore(t.Context(), dbURL)
	if err != nil {
		registryRuntime.Close()
		t.Fatalf("open Filing store: %v", err)
	}
	stores := &wiring.Stores{Registry: registryRuntime, Filing: filingRuntime}
	if err := stores.Ready(t.Context()); err != nil {
		stores.Close()
		t.Fatalf("both stores ready after first start: %v", err)
	}
	if _, err := filingRuntime.Exec(t.Context(),
		"INSERT INTO marker (note) VALUES ('restart')"); err != nil {
		stores.Close()
		t.Fatalf("write Filing marker: %v", err)
	}
	stores.Close()

	runServiceOnce(t, dbURL)
	registryRowsAfter, registryVersionAfter := gooseRows(t, admin, "registry.goose_db_version")
	filingRowsAfter, filingVersionAfter := gooseRows(t, admin, "filing.goose_db_version")
	if registryRowsAfter != registryRows || registryVersionAfter != registryVersion {
		t.Fatalf("registry migrations changed on restart: rows %d->%d version %d->%d",
			registryRows, registryRowsAfter, registryVersion, registryVersionAfter)
	}
	if filingRowsAfter != filingRows || filingVersionAfter != filingVersion {
		t.Fatalf("Filing migrations changed on restart: rows %d->%d version %d->%d",
			filingRows, filingRowsAfter, filingVersion, filingVersionAfter)
	}
	var markers int64
	if err := admin.QueryRow(t.Context(), "SELECT count(*) FROM filing.marker").Scan(&markers); err != nil {
		t.Fatalf("count Filing markers: %v", err)
	}
	if markers != 1 {
		t.Fatalf("Filing markers after restart = %d, want 1", markers)
	}

	// Readiness checks both migration sets and names each stale version.
	registryAdmin, err := store.New(t.Context(), dbURL, store.WithoutRuntimeRole())
	if err != nil {
		t.Fatalf("open admin registry store: %v", err)
	}
	filingAdmin, err := wiring.OpenFilingStore(t.Context(), dbURL, store.WithoutRuntimeRole())
	if err != nil {
		registryAdmin.Close()
		t.Fatalf("open admin Filing store: %v", err)
	}
	adminStores := &wiring.Stores{Registry: registryAdmin, Filing: filingAdmin}
	defer adminStores.Close()
	if _, err := registryAdmin.Exec(t.Context(), "DELETE FROM registry.goose_db_version"); err != nil {
		t.Fatalf("age registry schema: %v", err)
	}
	if _, err := filingAdmin.Exec(t.Context(), "DELETE FROM filing.goose_db_version"); err != nil {
		t.Fatalf("age Filing schema: %v", err)
	}
	err = adminStores.Ready(t.Context())
	if err == nil ||
		!strings.Contains(err.Error(), "registry: schema version 0") ||
		!strings.Contains(err.Error(), "filing: schema version 0") {
		t.Fatalf("stale readiness = %v, want both registry and Filing version errors", err)
	}
}
