package accounting

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
)

func reconciliationCall(t *testing.T, h http.Handler, actor *auth.Principal, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := api.WithRequestID(t.Context(), path)
	if actor != nil {
		ctx = auth.WithPrincipal(ctx, *actor)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, method, path, nil))
	return rec
}

func TestReconciliationRunHandlerReadsRunAndDifferences(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	f.clock = clock.NewFixedClock(time.Date(2026, 1, 14, 12, 0, 0, 0, time.UTC))
	if _, err := f.post(ctx, f.entry("assessed"), f.payment()); err != nil {
		t.Fatal(err)
	}
	clean := runProjectionReconciliation(t, f)
	handler := NewReconciliationHandler(f.store, f.pack, f.clock)
	officer := accountOfficer()
	cleanPath := "/api/v1/reconciliation-runs/" + strconv.FormatInt(clean.ID, 10)
	var got ReconciliationRun
	getLedgerResource(t, handler, officer, cleanPath, http.StatusOK, &got)
	if got.ID != clean.ID || got.Kind != projectionReconciliationKind || got.State != finished ||
		got.Differences == nil || len(got.Differences) != 0 {
		t.Fatalf("clean run = %+v", got)
	}
	f.balanceFixtureSQL(t, `UPDATE accounting.liability_balance
		SET debit_minor=debit_minor+100 WHERE liability_id=42 AND component='TAXLB'`)
	altered := runProjectionReconciliation(t, f)
	alteredPath := "/api/v1/reconciliation-runs/" + strconv.FormatInt(altered.ID, 10)
	getLedgerResource(t, handler, officer, alteredPath, http.StatusOK, &got)
	if got.ID != altered.ID || len(got.Differences) != 1 {
		t.Fatalf("altered run = %+v", got)
	}
	d := got.Differences[0]
	if d.Stream != liabilityBalanceStream || d.Subject != "LIAB-42/TAXLB" || d.Side != debitSide ||
		d.Expected != "12.34" || d.Found != "13.34" || d.State != differenceOpen {
		t.Fatalf("difference = %+v", d)
	}
	var audits int
	err := f.store.QueryRow(ctx, `SELECT count(*) FROM core.audit_record
		WHERE request_id=$1 AND action='protected_read' AND outcome='success'
		AND actor='staff' AND office='A' AND channel='staff' AND target_kind='reconciliation_run'
		AND target=$2 AND purpose='read_progress'`,
		alteredPath, "reconciliation-run-"+strconv.FormatInt(altered.ID, 10)).Scan(&audits)
	if err != nil || audits != 1 {
		t.Fatalf("read audit = %d, %v", audits, err)
	}
}

func TestReconciliationRunHandlerRefusals(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	f.clock = clock.NewFixedClock(time.Date(2026, 1, 14, 12, 0, 0, 0, time.UTC))
	handler := NewReconciliationHandler(f.store, f.pack, f.clock)
	officer := accountOfficer()
	for _, path := range []string{
		"/api/v1/reconciliation-runs/not-a-number",
		"/api/v1/reconciliation-runs/0",
		"/api/v1/reconciliation-runs/9999",
	} {
		getLedgerResource(t, handler, officer, path, http.StatusNotFound, nil)
	}
	w := jobWorker(t, f.store, f.clock.Now())
	other, err := w.Start(ctx, testKind, "2026-01-14", f.pack.Edition)
	if err != nil {
		t.Fatal(err)
	}
	getLedgerResource(t, handler, officer,
		"/api/v1/reconciliation-runs/"+strconv.FormatInt(other.ID, 10), http.StatusNotFound, nil)
	applicant := auth.Principal{ID: "applicant-1", Roles: []auth.Role{auth.RoleApplicant}, Office: "A"}
	rec := reconciliationCall(t, handler, &applicant, http.MethodGet,
		"/api/v1/reconciliation-runs/"+strconv.FormatInt(other.ID+1, 10))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("applicant = %d %s", rec.Code, rec.Body)
	}
	var refusals int
	err = f.store.QueryRow(ctx, `SELECT count(*) FROM core.audit_record
		WHERE action='refusal' AND outcome='denied' AND reason='role_missing'
		AND target_kind='reconciliation_run' AND actor='applicant-1'`).Scan(&refusals)
	if err != nil || refusals != 1 {
		t.Fatalf("denied audit = %d, %v", refusals, err)
	}
	rec = reconciliationCall(t, handler, nil, http.MethodGet, "/api/v1/reconciliation-runs/1")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d %s", rec.Code, rec.Body)
	}
	rec = reconciliationCall(t, handler, &officer, http.MethodPost, "/api/v1/reconciliation-runs/1")
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("POST = %d Allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
}

func TestReconciliationRunHandlerReportsFormattingFailure(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	f.clock = clock.NewFixedClock(time.Date(2026, 1, 14, 12, 0, 0, 0, time.UTC))
	if _, err := f.post(ctx, f.entry("assessed"), f.payment()); err != nil {
		t.Fatal(err)
	}
	f.balanceFixtureSQL(t, `UPDATE accounting.liability_balance
		SET debit_minor=debit_minor+100 WHERE liability_id=42 AND component='TAXLB'`)
	run := runProjectionReconciliation(t, f)
	f.pack.FractionalDigits = -1
	handler := NewReconciliationHandler(f.store, f.pack, f.clock)
	rec := reconciliationCall(t, handler, &auth.Principal{ID: "staff", Roles: []auth.Role{"accounting_officer"}},
		http.MethodGet, "/api/v1/reconciliation-runs/"+strconv.FormatInt(run.ID, 10))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("invalid pack read = %d %s", rec.Code, rec.Body)
	}
}
