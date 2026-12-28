package accounting

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func setupChartHandler(t *testing.T) (*Store, http.Handler) {
	t.Helper()
	st := accountStore(t)
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := LoadChart(t.Context(), st, pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	return st, NewChartHandler(st, pack, audit.NewWriter(c))
}

func TestChartReadsAndRefusals(t *testing.T) {
	t.Parallel()
	st, handler := setupChartHandler(t)
	officer := auth.Principal{ID: "staff", Roles: []auth.Role{"treasury_officer"}, Office: "B", Offices: []auth.Office{"B"}}
	read := func(id, suffix string, actor auth.Principal, status int, out any) {
		t.Helper()
		ctx := auth.WithPrincipal(api.WithRequestID(t.Context(), id), actor)
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, LedgerAccountsPath+suffix, nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s returned %d: %s", id, w.Code, w.Body)
		}
		if out != nil {
			if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
				t.Fatalf("%s: %v", id, err)
			}
		}
	}

	var roots []chartNode
	read("tree", "", officer, http.StatusOK, &roots)
	checkChartRoots(t, roots)
	var hits []ledgerAccount
	read("prefix", "?q=41", officer, http.StatusOK, &hits)
	if len(hits) < 2 || hits[0].Code != "4100" || !hits[0].ManualAllowed || hits[1].Code != "4110" || hits[1].ManualAllowed {
		t.Fatalf("prefix results = %+v", hits)
	}
	if err := LoadChart(t.Context(), st, nil); err != nil {
		t.Fatal(err)
	}
	var retired chartNode
	read("retired", "/4100", officer, http.StatusOK, &retired)
	if retired.Active || !retired.Leaf || retired.ManualAllowed || retired.Children == nil {
		t.Fatalf("retired account = %+v", retired)
	}

	read("unknown", "/absent", officer, http.StatusNotFound, nil)
	read("unicode", "?q=+%C3%A9+", officer, http.StatusUnprocessableEntity, nil)
	read("blank", "?q=", officer, http.StatusUnprocessableEntity, nil)
	applicant := auth.Principal{ID: "owner", Roles: []auth.Role{auth.RoleApplicant}}
	read("applicant", "/4100", applicant, http.StatusForbidden, nil)
	officer.Office = ""
	read("unassigned", "", officer, http.StatusForbidden, nil)
	checkChartAudit(t, st)
}

func checkChartRoots(t *testing.T, roots []chartNode) {
	t.Helper()
	if len(roots) != 1 || roots[0].Level != 1 || len(roots[0].Children) < 2 {
		t.Fatalf("chart roots = %+v", roots)
	}
	for _, child := range roots[0].Children {
		if !slices.Equal(child.Path, []string{roots[0].Code, child.Code}) || child.ManualAllowed {
			t.Fatalf("child = %+v", child)
		}
	}
}

func checkChartAudit(t *testing.T, st *Store) {
	t.Helper()
	var success, refusal int
	err := st.QueryRow(t.Context(), `SELECT
		count(*) FILTER (WHERE action=$1 AND target='4100' AND office='B' AND request_id='retired'),
		count(*) FILTER (WHERE action=$2 AND target='ledger_account' AND request_id='applicant' AND reason='role_missing')
		FROM core.audit_record WHERE target_kind='ledger_account'`,
		audit.ActionProtectedRead, audit.ActionRefusal).Scan(&success, &refusal)
	if err != nil || success != 1 || refusal != 1 {
		t.Fatalf("audited reads = %d, refusals = %d, error = %v", success, refusal, err)
	}
}

func TestChartReadOnlyAndUnavailable(t *testing.T) {
	t.Parallel()
	handler := NewChartHandler(nil, &countrypack.Pack{}, nil)
	for method, status := range map[string]int{http.MethodGet: http.StatusServiceUnavailable, http.MethodPost: http.StatusMethodNotAllowed} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, LedgerAccountsPath, nil))
		if w.Code != status || w.Header().Get("Content-Type") != api.ProblemMediaType {
			t.Errorf("%s returned %d: %s", method, w.Code, w.Body)
		}
	}
}
