package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/statistics"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/taxpayer"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

type snapshotFixture struct {
	url             string
	live, reporting *store.Store
	pack            *countrypack.Pack
	cutoff          time.Time
}

func newSnapshotFixture(t *testing.T) snapshotFixture {
	t.Helper()
	c := clock.RealClock{}
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	url := migratedDatabaseURL(t, `INSERT INTO taxpayer(reference,party,tin,registered_on,status,created_at)
 VALUES ('taxpayer','party','private-tin',current_date,'active',now())`)
	live, err := store.New(t.Context(), url, store.WithoutRuntimeRole())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(live.Close)
	reporting, err := store.New(t.Context(), url, store.ReportingPool())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reporting.Close)
	svc := statistics.NewService(reporting, pack, c)
	cutoff := c.Now().UTC().Truncate(time.Microsecond).Add(-2 * svc.RefreshInterval())
	first := statistics.NewService(reporting, pack, clock.NewFixedClock(cutoff))
	if err = first.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Make any fallback to the aggregate SQL fail, even if it returns identical counts.
	if _, err = live.Exec(t.Context(), `ALTER TABLE verification_check RENAME TO unavailable_checks`); err != nil {
		t.Fatal(err)
	}
	if err = first.Refresh(t.Context()); err != nil {
		t.Fatalf("completed window ran twice: %v", err)
	}
	return snapshotFixture{url, live, reporting, pack, cutoff}
}

func (f snapshotFixture) checkExports(t *testing.T, available bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	h := statistics.NewHandler(statistics.NewService(f.live, f.pack, clock.RealClock{}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, statistics.Path, nil))
	var out bytes.Buffer
	getenv := func(key string) string {
		if key == "DATABASE_URL" {
			return f.url
		}
		return ""
	}
	exit := start(ctx, getenv, &out, "register-statistics")
	if !available {
		if w.Code != http.StatusServiceUnavailable || exit != 1 || out.Len() != 0 {
			t.Fatalf("expired snapshot: HTTP %d, CLI %d %s", w.Code, exit, out.String())
		}
		return
	}
	if w.Code != http.StatusOK || exit != 0 || !bytes.Equal(w.Body.Bytes(), out.Bytes()) {
		t.Fatalf("API %d %s CLI %d %s", w.Code, w.Body, exit, out.String())
	}
	var report statistics.Report
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if !report.Cutoff.Equal(f.cutoff) || report.Status["active"] != 1 {
		t.Fatalf("lost published snapshot: %+v", report)
	}
}

func TestE11iFailedRefreshRetainsBothExportsUntilExpiry(t *testing.T) {
	t.Parallel()
	f := newSnapshotFixture(t)
	if err := statistics.NewService(f.reporting, f.pack, clock.RealClock{}).Refresh(t.Context()); err == nil {
		t.Fatal("expected refresh failure")
	}
	f.checkExports(t, true)
	maxAge := time.Duration(f.pack.Scheduling.StatisticsMaxAgeMinutes) * time.Minute
	if _, err := f.live.Exec(t.Context(), `UPDATE register_statistics SET cutoff=$1`, f.cutoff.Add(-maxAge)); err != nil {
		t.Fatal(err)
	}
	f.checkExports(t, false)
}

func TestE11iQueuedRefreshLeavesLookupAndSnapshotExportsAvailable(t *testing.T) {
	t.Parallel()
	f := newSnapshotFixture(t)
	for range 2 {
		rows, err := f.reporting.Query(t.Context(), "SELECT 1")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	queued := make(chan error, 1)
	go func() { queued <- statistics.NewService(f.reporting, f.pack, clock.RealClock{}).Refresh(ctx) }()
	checkInteractiveLookup(t, f)
	f.checkExports(t, true)
	cancel()
	if err := <-queued; !errors.Is(err, context.Canceled) {
		t.Fatalf("refresh did not queue: %v", err)
	}
}

func checkInteractiveLookup(t *testing.T, f snapshotFixture) {
	t.Helper()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	svc := taxpayer.NewService(f.live, f.pack, audit.NewWriter(c), c)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(api.WithRequestID(ctx, "reserved-lookup"), http.MethodGet, taxpayer.ValidityPath+"?number=VAT-ABC234", nil)
	w := httptest.NewRecorder()
	taxpayer.NewValidityHandler(svc, nil).ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("lookup failed: %d %s", w.Code, w.Body)
	}
}
