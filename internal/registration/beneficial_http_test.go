package registration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func decodeEffectiveOwnership(t *testing.T, rec *httptest.ResponseRecorder) EffectiveOwnership {
	t.Helper()
	var out EffectiveOwnership
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode effective ownership: %v; body=%s", err, rec.Body.String())
	}
	return out
}

// requireOwnershipReads checks how many successful graph reads were audited.
func requireOwnershipReads(t *testing.T, s *testServer, want int64) {
	t.Helper()
	requireRows(t, s, "audited ownership reads", want, `SELECT count(*) FROM audit_record WHERE action='protected_read' AND outcome='success' AND purpose=$1`, purposeOwnershipRead)
}

func e7dEffectiveOwnershipPath(tin string) string {
	return "/api/v1/taxpayers/" + tin + "/effective-ownership"
}

func TestE7dEffectiveOwnershipHTTPTraversesParentShare(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	parent := e7dApproveCompany(t, s, "00009041", "Parent HTTP Ltd", nil)
	parentTIN := parent.Taxpayer.TIN
	e7dDeclare(t, s, parentTIN, []any{
		map[string]any{"role": "shareholder", "full_name": "Ada Lovelace", "ownership_percent": "60"},
	})
	subsidiary := e7dApproveCompany(t, s, "00009042", "Subsidiary HTTP Ltd", []any{
		map[string]any{"kind": "parent", "country": "HOME", "tin": parentTIN,
			"ownership_percent": "50", "effective_start": "2026-01-01"},
	})
	rec := s.request(t, tokenCheckerA, http.MethodGet,
		e7dEffectiveOwnershipPath(subsidiary.Taxpayer.TIN)+"?date=2026-04-30", "", "")
	assertStatus(t, rec, http.StatusOK)
	out := decodeEffectiveOwnership(t, rec)
	if out.TIN != subsidiary.Taxpayer.TIN || out.AsOf != "2026-04-30" || len(out.Owners) != 1 {
		t.Fatalf("effective ownership = %+v, want 1 owner on 2026-04-30", out)
	}
	owner := out.Owners[0]
	if owner.FullName != "Ada L." || owner.EffectivePercent != "30" || len(owner.Paths) != 1 {
		t.Fatalf("owner = %+v, want Ada L. at 30 with 1 path", owner)
	}
	links := owner.Paths[0].Links
	if len(links) != 2 || links[0].From != subsidiary.Taxpayer.TIN || links[0].To != parentTIN ||
		links[0].Percent != "50" || links[1].From != parentTIN || links[1].To != owner.Key || links[1].Percent != "60" {
		t.Fatalf("path links = %+v, want subsidiary->parent and parent->person", links)
	}
	requireOwnershipReads(t, s, 1)
	requireRows(t, s, "read audit naming the subsidiary", 1, `SELECT count(*) FROM audit_record WHERE action='protected_read' AND outcome='success' AND actor='principal-checker-a' AND purpose=$1 AND target=$2`, purposeOwnershipRead, subsidiary.Party)
}

func TestE7dEffectiveOwnershipHTTPAddsDirectStakeOnDateBoundary(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	parent := e7dApproveCompany(t, s, "00009051", "Parent Boundary HTTP Ltd", nil)
	e7dDeclare(t, s, parent.Taxpayer.TIN, []any{
		map[string]any{"role": "shareholder", "full_name": "Ada Lovelace", "ownership_percent": "60"},
	})
	subsidiary := e7dApproveCompany(t, s, "00009052", "Subsidiary Boundary HTTP Ltd", []any{
		map[string]any{"kind": "parent", "country": "HOME", "tin": parent.Taxpayer.TIN,
			"ownership_percent": "50", "effective_start": "2026-01-01"},
	})
	e7dDeclare(t, s, subsidiary.Taxpayer.TIN, []any{
		map[string]any{"role": "shareholder", "full_name": "Ada Lovelace", "ownership_percent": "5",
			"effective_start": "2026-01-01", "effective_end": "2026-06-01"},
	})
	base := e7dEffectiveOwnershipPath(subsidiary.Taxpayer.TIN)
	may := s.request(t, tokenAuditorA, http.MethodGet, base+"?date=2026-05-31", "", "")
	assertStatus(t, may, http.StatusOK)
	mayOwnership := decodeEffectiveOwnership(t, may)
	if len(mayOwnership.Owners) != 1 || mayOwnership.Owners[0].EffectivePercent != "35" ||
		len(mayOwnership.Owners[0].Paths) != 2 {
		t.Fatalf("31 May owners = %+v, want 35 across 2 paths", mayOwnership.Owners)
	}
	june := s.request(t, tokenCheckerA, http.MethodGet, base+"?date=2026-06-01", "", "")
	assertStatus(t, june, http.StatusOK)
	juneOwnership := decodeEffectiveOwnership(t, june)
	if len(juneOwnership.Owners) != 1 || juneOwnership.Owners[0].EffectivePercent != "30" ||
		len(juneOwnership.Owners[0].Paths) != 1 {
		t.Fatalf("1 June owners = %+v, want 30 across 1 path", juneOwnership.Owners)
	}
	requireOwnershipReads(t, s, 2)
	requireRows(t, s, "reads by the auditor", 1, `SELECT count(*) FROM audit_record WHERE action='protected_read' AND purpose=$1 AND actor=$2`, purposeOwnershipRead, string(testPrincipals()[tokenAuditorA].ID))
	requireRows(t, s, "reads by the checker", 1, `SELECT count(*) FROM audit_record WHERE action='protected_read' AND purpose=$1 AND actor='principal-checker-a'`, purposeOwnershipRead)
}

func TestE7dEffectiveOwnershipHTTPFlagsCycleAndKeepsTotals(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	parent := e7dApproveCompany(t, s, "00009061", "Parent Cycle HTTP Ltd", nil)
	parentTIN := parent.Taxpayer.TIN
	e7dDeclare(t, s, parentTIN, []any{
		map[string]any{"role": "shareholder", "full_name": "Ada Lovelace", "ownership_percent": "60"},
	})
	subsidiary := e7dApproveCompany(t, s, "00009062", "Subsidiary Cycle HTTP Ltd", []any{
		map[string]any{"kind": "parent", "country": "HOME", "tin": parentTIN,
			"ownership_percent": "50", "effective_start": "2026-01-01"},
	})
	back := mustJSON(t, []any{
		map[string]any{"kind": "parent", "country": "HOME", "tin": subsidiary.Taxpayer.TIN,
			"ownership_percent": "100", "effective_start": "2026-01-01"},
	})
	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_profile_version SET profile = jsonb_set(profile, '{relationships}', $2::jsonb)
		 WHERE party = $1 AND revision = 1`, parent.Party, back); err != nil {
		t.Fatalf("add cycle link on parent: %v", err)
	}
	rec := s.request(t, tokenCheckerA, http.MethodGet,
		e7dEffectiveOwnershipPath(subsidiary.Taxpayer.TIN)+"?date=2026-04-30", "", "")
	assertStatus(t, rec, http.StatusOK)
	out := decodeEffectiveOwnership(t, rec)
	if len(out.Owners) != 1 || out.Owners[0].EffectivePercent != "30" ||
		len(out.Owners[0].Paths) != 1 || len(out.Cycles) == 0 {
		t.Fatalf("cycle result = %+v, want one 30%% owner and a cycle flag", out)
	}
	cycle := out.Cycles[0]
	if cycle.RepeatedTIN != subsidiary.Taxpayer.TIN || len(cycle.Path) != 3 {
		t.Fatalf("cycle flag = %+v, want repeated %s over 3 nodes", cycle, subsidiary.Taxpayer.TIN)
	}
	requireOwnershipReads(t, s, 1)
}

func TestE7dEffectiveOwnershipHTTPRefusesPublicCallers(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := e7cApproveCompany(t, s)
	path := e7dEffectiveOwnershipPath(app.Taxpayer.TIN)
	for _, tc := range []struct {
		name  string
		token string
	}{{"applicant", tokenOwner}, {"maker", tokenMakerA}} {
		rec := s.request(t, tc.token, http.MethodGet, path+"?date=2026-04-30", "", "")
		assertStatus(t, rec, http.StatusForbidden)
		if problem := decodeProblem(t, rec); problem.Status != http.StatusForbidden {
			t.Fatalf("%s problem status = %d, want 403", tc.name, problem.Status)
		}
	}
	requireOwnershipReads(t, s, 0)
	// The role gate stops these callers before any graph read, so no
	// ownership-purpose audit row of any kind exists.
	requireRows(t, s, "ownership audit rows", 0, `SELECT count(*) FROM audit_record WHERE purpose=$1`, purposeOwnershipRead)
	h := handler{svc: s.svc}
	rec := httptest.NewRecorder()
	h.handleEffectiveOwnership(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x", nil))
	assertStatus(t, rec, http.StatusMethodNotAllowed)
	rec = httptest.NewRecorder()
	h.handleEffectiveOwnership(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", nil))
	assertStatus(t, rec, http.StatusUnauthorized)
}

func TestE7dEffectiveOwnershipHTTPRejectsBadDateAndDefaultsToClock(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	company := e7dApproveCompany(t, s, "00009071", "Parent Date HTTP Ltd", nil)
	e7dDeclare(t, s, company.Taxpayer.TIN, []any{
		map[string]any{"role": "shareholder", "full_name": "Ada Lovelace", "ownership_percent": "60"},
	})
	path := e7dEffectiveOwnershipPath(company.Taxpayer.TIN)
	bad := s.request(t, tokenCheckerA, http.MethodGet, path+"?date=2026-02-30", "", "")
	assertStatus(t, bad, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, bad).Errors, datePointer); !ok || issue.Reason != reasonInvalidDate {
		t.Fatalf("bad date errors = %+v, want %s invalid date", decodeProblem(t, bad).Errors, datePointer)
	}
	requireOwnershipReads(t, s, 0)
	defaulted := s.request(t, tokenCheckerA, http.MethodGet, path, "", "")
	assertStatus(t, defaulted, http.StatusOK)
	out := decodeEffectiveOwnership(t, defaulted)
	if out.AsOf != "2026-12-15" || len(out.Owners) != 1 || out.Owners[0].EffectivePercent != "60" {
		t.Fatalf("default date ownership = %+v, want as_of 2026-12-15 and owner at 60", out)
	}
	requireOwnershipReads(t, s, 1)
}

func TestE7dEffectiveOwnershipHTTPNotFound(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := e7cApproveCompany(t, s)
	rec := s.request(t, tokenCheckerA, http.MethodGet,
		e7dEffectiveOwnershipPath("000000024")+"?date=2026-04-30", "", "")
	assertStatus(t, rec, http.StatusNotFound)
	if problem := decodeProblem(t, rec); problem.Status != http.StatusNotFound {
		t.Fatalf("unknown tin problem status = %d, want 404", problem.Status)
	}
	rec = s.request(t, tokenCheckerB, http.MethodGet,
		e7dEffectiveOwnershipPath(app.Taxpayer.TIN)+"?date=2026-04-30", "", "")
	assertStatus(t, rec, http.StatusNotFound)
	requireOwnershipReads(t, s, 0)
	requireRows(t, s, "not-found refusal audit rows", 2, `SELECT count(*) FROM audit_record WHERE action='refusal' AND outcome='denied' AND reason='not_found' AND purpose=$1`, purposeOwnershipRead)
	requireRows(t, s, "audit rows naming the company", 0, `SELECT count(*) FROM audit_record WHERE purpose=$1 AND target=$2`, purposeOwnershipRead, app.Party)
}
