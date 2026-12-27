package accounting

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
)

func sweepHTTP(t *testing.T, h http.Handler, method, path, body string, role auth.Role) *httptest.ResponseRecorder {
	t.Helper()
	ctx := api.WithRequestID(t.Context(), "sweep-request")
	if role != "" {
		ctx = auth.WithPrincipal(ctx, auth.Principal{ID: "sweep-reader", Roles: []auth.Role{role}, Office: "A"})
	}
	req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func sweepHandlerFixture(t *testing.T) (assessmentFixture, http.Handler, JobRun, string) {
	t.Helper()
	f := newAssessmentFixture(t)
	h := NewCreditSweepHandler(f.store, f.Pack, f.Clock)
	run, err := StartCreditSweep(t.Context(), f.store, f.Clock, f.Pack, CreditSweepRequest{})
	if err != nil {
		t.Fatal(err)
	}
	return f, h, run, "/api/v1/credit-sweeps/" + strconv.FormatInt(run.ID, 10)
}

func TestCreditSweepHandlerAuthorization(t *testing.T) {
	t.Parallel()
	f, h, run, item := sweepHandlerFixture(t)
	if rec := sweepHTTP(t, h, http.MethodGet, item, "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated read = %d %s", rec.Code, rec.Body)
	}
	if rec := sweepHTTP(t, h, http.MethodGet, item, "", auth.RoleApplicant); rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Body.String(), "role_missing") {
		t.Fatalf("applicant read = %d %s", rec.Code, rec.Body)
	}
	for _, role := range []auth.Role{officer, "accounting_supervisor", "chief_accountant", "treasury_officer"} {
		rec := sweepHTTP(t, h, http.MethodGet, item, "", role)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s read = %d %s", role, rec.Code, rec.Body)
		}
		var view CreditSweepRun
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || view.ID != run.ID ||
			view.State != claimed || view.Preview || view.Allocations == nil {
			t.Fatalf("%s run = %s, %v", role, rec.Body, err)
		}
	}
	var audited int
	err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM core.audit_record
		WHERE actor='sweep-reader' AND request_id='sweep-request' AND target_kind='accounting_job'
		  AND outcome='success'`).Scan(&audited)
	if err != nil || audited != 4 {
		t.Fatalf("audited reads = %d, %v", audited, err)
	}
}

func TestCreditSweepHandlerMethodAndMissingReads(t *testing.T) {
	t.Parallel()
	f, h, _, item := sweepHandlerFixture(t)
	if rec := sweepHTTP(t, h, http.MethodGet, "/api/v1/credit-sweeps", "", officer); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("collection GET = %d %s", rec.Code, rec.Body)
	}
	if rec := sweepHTTP(t, h, http.MethodPost, item, `{}`, officer); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("item POST = %d %s", rec.Code, rec.Body)
	}
	for _, path := range []string{"/api/v1/credit-sweeps/999", "/api/v1/credit-sweeps/invalid", item + "/extra"} {
		if rec := sweepHTTP(t, h, http.MethodGet, path, "", officer); rec.Code != http.StatusNotFound {
			t.Fatalf("missing run %s = %d %s", path, rec.Code, rec.Body)
		}
	}
	worker := jobWorker(t, f.store, f.Clock.Now())
	other := startTestJob(t, worker, "other")
	if rec := sweepHTTP(t, h, http.MethodGet,
		"/api/v1/credit-sweeps/"+strconv.FormatInt(other.ID, 10), "", officer); rec.Code != http.StatusNotFound {
		t.Fatalf("other kind read = %d %s", rec.Code, rec.Body)
	}
}

func TestCreditSweepHandlerValidationConflictAndUnavailable(t *testing.T) {
	t.Parallel()
	f, h, _, item := sweepHandlerFixture(t)
	if rec := sweepHTTP(t, h, http.MethodPost, "/api/v1/credit-sweeps", "not json", officer); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json = %d %s", rec.Code, rec.Body)
	}
	if rec := sweepHTTP(t, h, http.MethodPost, "/api/v1/credit-sweeps", `{"unknown":1}`, officer); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field = %d %s", rec.Code, rec.Body)
	}
	if rec := sweepHTTP(t, h, http.MethodPost, "/api/v1/credit-sweeps", `{}`, officer); rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), "job_running") {
		t.Fatalf("active run conflict = %d %s", rec.Code, rec.Body)
	}
	unavailable := NewCreditSweepHandler(nil, f.Pack, f.Clock)
	if rec := sweepHTTP(t, unavailable, http.MethodPost, "/api/v1/credit-sweeps", `{}`, officer); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable start = %d %s", rec.Code, rec.Body)
	}
	if rec := sweepHTTP(t, unavailable, http.MethodGet, item, "", officer); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable read = %d %s", rec.Code, rec.Body)
	}
}

func TestCreditSweepHandlerPreviewRun(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	accountWithCreditAndDebt(t, f, 30_000, 50_000)
	h := NewCreditSweepHandler(f.store, f.Pack, f.Clock)
	var journalsBefore int
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM ledger_journal`).Scan(&journalsBefore); err != nil {
		t.Fatal(err)
	}
	rec := sweepHTTP(t, h, http.MethodPost, "/api/v1/credit-sweeps", `{"preview":true}`, officer)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("preview start = %d %s", rec.Code, rec.Body)
	}
	var started CreditSweepRun
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil || started.ID == 0 || !started.Preview {
		t.Fatalf("started run = %s, %v", rec.Body, err)
	}
	location := rec.Header().Get("Location")
	if location != "/api/v1/credit-sweeps/"+strconv.FormatInt(started.ID, 10) {
		t.Fatalf("location = %q", location)
	}
	view := waitForSweep(t, h, location)
	if view.State != finished || !view.Preview || len(view.Allocations) != 1 ||
		view.Allocations[0].Amount != "300.00" {
		t.Fatalf("preview view = %+v", view)
	}
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM ledger_journal)=$1
		AND (SELECT count(*) FROM allocation)=0
		AND (SELECT b.debit_minor-b.credit_minor FROM liability_balance b LIMIT 1)=50000`,
		journalsBefore).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("preview wrote no journal = %v, %v", ok, err)
	}
}

func waitForSweep(t *testing.T, h http.Handler, location string) CreditSweepRun {
	t.Helper()
	deadline, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		rec := sweepHTTP(t, h, http.MethodGet, location, "", officer)
		if rec.Code != http.StatusOK {
			t.Fatalf("read run = %d %s", rec.Code, rec.Body)
		}
		var view CreditSweepRun
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode run = %v", err)
		}
		if view.State == finished || view.State == stopped {
			return view
		}
		select {
		case <-deadline.Done():
			t.Fatalf("sweep run did not finish: %+v", view)
		case <-time.After(5 * time.Millisecond):
		}
	}
}
