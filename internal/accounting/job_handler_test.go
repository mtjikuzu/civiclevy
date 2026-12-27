package accounting

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
)

const officer auth.Role = "accounting_officer"

func jobResponse(ctx context.Context, t *testing.T, h http.Handler, method, path string, role auth.Role, status int) string {
	t.Helper()
	return progressResponse(ctx, t, h, method, JobsPath+path, role, status)
}

func progressResponse(ctx context.Context, t *testing.T, h http.Handler, method, path string, role auth.Role, status int) string {
	t.Helper()
	ctx = api.WithRequestID(ctx, "example-request")
	if role != "" {
		ctx = auth.WithPrincipal(ctx, auth.Principal{ID: "reader", Roles: []auth.Role{role}, Office: "A"})
	}
	r := httptest.NewRequestWithContext(ctx, method, path, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != status || (status >= 400 && w.Header().Get("Content-Type") != api.ProblemMediaType) {
		t.Fatalf("%s %s = %d %s, want %d", method, path, w.Code, w.Body, status)
	}
	return w.Body.String()
}

func TestJobReadsAreScopedAndAudited(t *testing.T) {
	t.Parallel()
	db, worker, run := jobFixture(t)
	h := NewJobHandler(db, worker.clock)
	path := "/" + strconv.FormatInt(run.ID, 10)
	for _, url := range []string{"", path, "/999"} {
		body := jobResponse(t.Context(), t, h, http.MethodGet, url, auth.RoleApplicant, http.StatusForbidden)
		if !strings.Contains(body, "role_missing") {
			t.Fatalf("refusal = %s", body)
		}
	}
	for _, role := range []auth.Role{officer, "accounting_supervisor", "chief_accountant", "treasury_officer"} {
		body := jobResponse(t.Context(), t, h, http.MethodGet, path, role, http.StatusOK)
		var got JobRun
		if err := json.Unmarshal([]byte(body), &got); err != nil || got.ID != run.ID || got.State != claimed || !got.Cutoff.Equal(run.Cutoff) {
			t.Fatalf("read run = %s, %v", body, err)
		}
	}
	var denied, success int
	err := db.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE outcome='denied'), count(*) FILTER (WHERE outcome='success')
		FROM core.audit_record WHERE actor='reader' AND request_id='example-request' AND target_kind='accounting_job'`).Scan(&denied, &success)
	if err != nil || denied != 3 || success != 4 {
		t.Fatalf("audit denied=%d success=%d, %v", denied, success, err)
	}
}

func TestJobListFiltersByKindAndPagesByID(t *testing.T) {
	t.Parallel()
	db, worker, run := jobFixture(t)
	h := NewJobHandler(db, worker.clock)
	other := startTestJob(t, worker, "other")
	list := func(query string) []JobRun {
		t.Helper()
		body := jobResponse(t.Context(), t, h, http.MethodGet, query, officer, http.StatusOK)
		var runs []JobRun
		if err := json.Unmarshal([]byte(body), &runs); err != nil || runs == nil {
			t.Fatalf("jobs = %s, %v", body, err)
		}
		return runs
	}
	if all := list(""); len(all) != 2 || all[0].ID != other.ID {
		t.Fatalf("all = %v", all)
	}
	if got := list("?kind=" + testKind); len(got) != 1 || got[0].ID != run.ID {
		t.Fatalf("filtered = %v", got)
	}
	if got := list("?before=" + strconv.FormatInt(other.ID, 10)); len(got) != 1 || got[0].ID != run.ID {
		t.Fatalf("page = %v", got)
	}
	if got := list("?kind=unknown"); len(got) != 0 {
		t.Fatalf("unexpected runs = %v", got)
	}
	jobResponse(t.Context(), t, h, http.MethodGet, "", "", http.StatusUnauthorized)
	jobResponse(t.Context(), t, h, http.MethodPost, "", officer, http.StatusMethodNotAllowed)
	jobResponse(t.Context(), t, h, http.MethodGet, "?before=-1", officer, http.StatusUnprocessableEntity)
	for _, path := range []string{"/999", "/invalid", "/1/extra"} {
		jobResponse(t.Context(), t, h, http.MethodGet, path, officer, http.StatusNotFound)
	}
}
