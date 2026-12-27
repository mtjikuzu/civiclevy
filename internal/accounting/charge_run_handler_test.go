package accounting

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
)

func chargeRunHTTP(t *testing.T, h http.Handler, method, path string, role auth.Role) *httptest.ResponseRecorder {
	t.Helper()
	ctx := api.WithRequestID(t.Context(), "charge-run-request")
	if role != "" {
		ctx = auth.WithPrincipal(ctx, auth.Principal{ID: "charge-run-reader", Roles: []auth.Role{role}, Office: "A"})
	}
	req := httptest.NewRequestWithContext(ctx, method, path, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func chargeRunHandlerFixture(t *testing.T) (assessmentFixture, http.Handler, JobRun, string) {
	t.Helper()
	f := newAssessmentFixture(t)
	h := NewChargeRunHandler(f.store, f.Clock)
	run, err := StartChargesRun(t.Context(), f.store, f.Clock, f.Pack, "2026-01-30")
	if err != nil {
		t.Fatal(err)
	}
	return f, h, run, "/api/v1/charge-runs/" + strconv.FormatInt(run.ID, 10)
}

func TestChargeRunHandlerAuthorization(t *testing.T) {
	t.Parallel()
	f, h, run, item := chargeRunHandlerFixture(t)
	if rec := chargeRunHTTP(t, h, http.MethodGet, item, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated read = %d %s", rec.Code, rec.Body)
	}
	if rec := chargeRunHTTP(t, h, http.MethodGet, item, auth.RoleApplicant); rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Body.String(), "role_missing") {
		t.Fatalf("applicant read = %d %s", rec.Code, rec.Body)
	}
	for _, role := range []auth.Role{officer, "accounting_supervisor", "chief_accountant", "treasury_officer"} {
		rec := chargeRunHTTP(t, h, http.MethodGet, item, role)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s read = %d %s", role, rec.Code, rec.Body)
		}
		var view JobRun
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || view.ID != run.ID ||
			view.Kind != chargesKind || view.State != claimed || view.AsOf != run.AsOf ||
			view.PackVersion != run.PackVersion || !view.Cutoff.Equal(run.Cutoff) {
			t.Fatalf("%s run = %s, %v", role, rec.Body, err)
		}
	}
	var denied, success int
	err := f.store.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE outcome='denied'),
		count(*) FILTER (WHERE outcome='success')
		FROM core.audit_record
		WHERE actor='charge-run-reader' AND request_id='charge-run-request'
		  AND target_kind='accounting_job'`).Scan(&denied, &success)
	if err != nil || denied != 1 || success != 4 {
		t.Fatalf("audited reads denied=%d success=%d, %v", denied, success, err)
	}
}

func TestChargeRunHandlerMethodAndMissingReads(t *testing.T) {
	t.Parallel()
	f, h, _, item := chargeRunHandlerFixture(t)
	if rec := chargeRunHTTP(t, h, http.MethodPost, item, officer); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("item POST = %d %s", rec.Code, rec.Body)
	}
	for _, path := range []string{
		"/api/v1/charge-runs/999", "/api/v1/charge-runs/invalid", item + "/extra",
		"/api/v1/charge-runs",
	} {
		if rec := chargeRunHTTP(t, h, http.MethodGet, path, officer); rec.Code != http.StatusNotFound {
			t.Fatalf("missing run %s = %d %s", path, rec.Code, rec.Body)
		}
	}
	other := startTestJob(t, jobWorker(t, f.store, f.Clock.Now()), "other")
	if rec := chargeRunHTTP(t, h, http.MethodGet,
		"/api/v1/charge-runs/"+strconv.FormatInt(other.ID, 10), officer); rec.Code != http.StatusNotFound {
		t.Fatalf("other kind read = %d %s", rec.Code, rec.Body)
	}
	unavailable := NewChargeRunHandler(nil, f.Clock)
	if rec := chargeRunHTTP(t, unavailable, http.MethodGet, item, officer); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable read = %d %s", rec.Code, rec.Body)
	}
	if rec := chargeRunHTTP(t, NewChargeRunHandler(f.store, nil), http.MethodGet, item, officer); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing clock read = %d %s", rec.Code, rec.Body)
	}
}
