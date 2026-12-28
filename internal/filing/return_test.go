package filing_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

var f1iInstant = time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)

func f1iClock() clock.Clock { return clock.NewFixedClock(f1iInstant) }

func f1iPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(f1iClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	return pack
}

func f1iHandler(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	st := openFilingTestStore(t)
	return filing.NewReturnHandler(st, f1iPack(t), f1iClock(), f1oTestOptions()...), st
}

func f1iRequest(t *testing.T, handler http.Handler, actor auth.Principal,
	method, target, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		method, target, strings.NewReader(body))
	if body == "" {
		req.Body = http.NoBody
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f1iRequestNoPrincipal(t *testing.T, handler http.Handler,
	method, target, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f1iDecodeReturn(t *testing.T, rec *httptest.ResponseRecorder, want int) filing.ReturnView {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var view filing.ReturnView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode return view: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func f1iAssertProblem(t *testing.T, rec *httptest.ResponseRecorder,
	want int, pointer, reason string,
) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != api.ProblemMediaType {
		t.Fatalf("Content-Type = %q, want %q", got, api.ProblemMediaType)
	}
	var problem api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem: %v; body=%s", err, rec.Body.String())
	}
	if problem.Status != want || problem.Title == "" || problem.Detail == "" {
		t.Fatalf("problem = %+v, want status %d with title and detail", problem, want)
	}
	if pointer != "" {
		found := false
		for _, issue := range problem.Errors {
			if issue.Pointer == pointer && issue.Reason == reason && issue.Detail != "" {
				found = true
			}
		}
		if !found {
			t.Fatalf("problem errors = %+v, want %s %s with detail", problem.Errors, pointer, reason)
		}
	}
}

func f1iSeedRegistration(t *testing.T, st *store.Store, reg string) {
	t.Helper()
	insertFilingView(t, st, reg, "000000001", "principal-owner", "A", "vat")
}

func f1iSeedObligation(t *testing.T, st *store.Store, reg, ref, periodStart, opensOn, state string) {
	t.Helper()
	insertFilingObligation(t, st, f1eObligation{
		ref: ref, registration: reg, periodStart: periodStart, opensOn: opensOn,
		statutory: "2027-01-20", effective: "2027-02-20", state: state,
	})
}

func f1iOpenReturn(t *testing.T, handler http.Handler, obligation string) filing.ReturnView {
	t.Helper()
	view := f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		"/api/v1/obligations/"+obligation+"/returns", ""), http.StatusCreated)
	if view.Reference == "" || view.State != filing.ReturnStateDraft || view.Revision != 1 {
		t.Fatalf("opened return = %+v, want draft at revision 1", view)
	}
	return view
}

func f1iDraftPath(ref string) string { return "/api/v1/returns/" + ref + "/draft" }

func f1iSaveBody(revision int, fields map[string]string) string {
	body, _ := json.Marshal(map[string]any{"revision": revision, "fields": fields})
	return string(body)
}

func f1iSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(),
		`SELECT COALESCE((SELECT string_agg(to_jsonb(tr)::text, ',' ORDER BY tr.reference)
		                 FROM tax_return tr), '') || '|' ||
		        COALESCE((SELECT string_agg(to_jsonb(rd)::text, ',' ORDER BY rd."return")
		                 FROM return_draft rd), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("read return snapshot: %v", err)
	}
	return strings.Trim(snapshot, "|")
}

func f1iCheckerB() auth.Principal {
	return auth.Principal{
		ID: "principal-checker-b", Roles: []auth.Role{auth.RoleChecker},
		Office: "B", Offices: []auth.Office{"B"}, Segments: []string{"small"},
	}
}

func TestF1iOpenSaveAndReadDraftReturnThroughHTTP(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")

	opened := f1iOpenReturn(t, handler, "ob-1")
	if !strings.HasPrefix(opened.Reference, "return-") || opened.Obligation != "ob-1" ||
		opened.RegistrationReference != "typereg-1" || opened.ReturnType != "vat_monthly" ||
		opened.DefinitionVersion != 1 || opened.Currency != "example" ||
		opened.UpdatedBy != "principal-owner" || len(opened.Fields) != 0 {
		t.Fatalf("opened return = %+v", opened)
	}
	if got := f1iSnapshot(t, st); !strings.Contains(got, `"definition_version": 1`) ||
		!strings.Contains(got, `"revision": 1`) {
		t.Fatalf("stored return = %s, want definition 1 at revision 1", got)
	}

	saved := f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference),
		f1iSaveBody(1, map[string]string{
			"box_01_std_sales": "250000.00", "box_03_input_vat": "9000.00",
		})), http.StatusOK)
	if saved.Revision != 2 || string(saved.Fields["box_01_std_sales"]) != `"250000.00"` ||
		string(saved.Fields["box_03_input_vat"]) != `"9000.00"` || len(saved.Fields) != 2 ||
		saved.UpdatedBy != "principal-owner" {
		t.Fatalf("saved return = %+v", saved)
	}
	fresh := f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/returns/"+opened.Reference, ""), http.StatusOK)
	if fresh.Revision != 2 || len(fresh.Fields) != 2 ||
		string(fresh.Fields["box_01_std_sales"]) != `"250000.00"` ||
		string(fresh.Fields["box_03_input_vat"]) != `"9000.00"` {
		t.Fatalf("fresh read = %+v", fresh)
	}

	next := f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference),
		`{"revision":2,"currency":"example","fields":{"box_01_std_sales":"250000.00","box_04_import_vat":"1000.00"}}`),
		http.StatusOK)
	if next.Revision != 3 || len(next.Fields) != 2 || string(next.Fields["box_04_import_vat"]) != `"1000.00"` {
		t.Fatalf("next save = %+v", next)
	}
}

func TestF1iRefusesBadShapeAndStaleRevisionWithoutWriting(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1iOpenReturn(t, handler, "ob-1")
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference),
		f1iSaveBody(1, map[string]string{"box_01_std_sales": "250000.00"})), http.StatusOK)

	cases := []struct {
		name    string
		actor   auth.Principal
		body    string
		status  int
		pointer string
		reason  string
	}{
		{"excess precision", f1eOwner1(),
			f1iSaveBody(2, map[string]string{"box_01_std_sales": "10.005"}),
			http.StatusUnprocessableEntity, "/fields/box_01_std_sales", "excess_precision"},
		{"unknown field", f1eOwner1(),
			`{"revision":2,"fields":{"box_99":"1.00"}}`,
			http.StatusUnprocessableEntity, "/fields/box_99", "unknown_field"},
		{"wrong type", f1eOwner1(),
			`{"revision":2,"fields":{"box_01_std_sales":250000}}`,
			http.StatusUnprocessableEntity, "/fields/box_01_std_sales", "wrong_type"},
		{"currency mismatch", f1eOwner1(),
			`{"revision":2,"currency":"other","fields":{}}`,
			http.StatusUnprocessableEntity, "/currency", "currency_mismatch"},
		{"missing revision", f1eOwner1(),
			`{"fields":{}}`,
			http.StatusUnprocessableEntity, "/revision", "required"},
		{"stale revision", f1eOwner1(),
			f1iSaveBody(1, map[string]string{"box_01_std_sales": "1.00"}),
			http.StatusConflict, "/revision", "stale_revision"},
		{"other applicant", f1eOwner2(),
			f1iSaveBody(2, map[string]string{"box_01_std_sales": "1.00"}),
			http.StatusNotFound, "", ""},
		{"staff cannot save", f1eCheckerA(),
			f1iSaveBody(2, map[string]string{"box_01_std_sales": "1.00"}),
			http.StatusNotFound, "", ""},
	}
	before := f1iSnapshot(t, st)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := f1iRequest(t, handler, tc.actor, http.MethodPut,
				f1iDraftPath(opened.Reference), tc.body)
			f1iAssertProblem(t, rec, tc.status, tc.pointer, tc.reason)
			if got := f1iSnapshot(t, st); got != before {
				t.Fatalf("%s changed stored state: before=%s after=%s", tc.name, before, got)
			}
		})
	}

	missing := f1iRequestNoPrincipal(t, handler, http.MethodPut,
		f1iDraftPath(opened.Reference), f1iSaveBody(2, map[string]string{"box_01_std_sales": "1.00"}))
	f1iAssertProblem(t, missing, http.StatusUnauthorized, "", "")
	if got := f1iSnapshot(t, st); got != before {
		t.Fatalf("missing principal changed stored state: before=%s after=%s", before, got)
	}
	malformed := f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference), `{`)
	f1iAssertProblem(t, malformed, http.StatusBadRequest, "", "")
	if got := f1iSnapshot(t, st); got != before {
		t.Fatalf("malformed body changed stored state: before=%s after=%s", before, got)
	}
}

func TestF1iOpenRefusalsLeaveStateUnchanged(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-scheduled", "2027-01-01", "2027-02-01", "scheduled")
	f1iSeedObligation(t, st, "typereg-1", "ob-cancelled", "2026-11-01", "2026-12-01", "cancelled")
	f1iSeedObligation(t, st, "typereg-1", "ob-waived", "2026-10-01", "2026-11-01", "waived")
	f1iSeedObligation(t, st, "typereg-1", "ob-filed", "2026-09-01", "2026-10-01", "filed")
	f1iSeedObligation(t, st, "typereg-1", "ob-open", "2026-08-01", "2026-09-01", "open")

	opened := f1iOpenReturn(t, handler, "ob-open")
	before := f1iSnapshot(t, st)
	cases := []struct {
		name    string
		actor   auth.Principal
		path    string
		status  int
		pointer string
		reason  string
	}{
		{"window not open", f1eOwner1(), "/api/v1/obligations/ob-scheduled/returns",
			http.StatusConflict, "/obligation", "obligation_not_open"},
		{"cancelled", f1eOwner1(), "/api/v1/obligations/ob-cancelled/returns",
			http.StatusConflict, "/obligation", "obligation_cancelled"},
		{"waived", f1eOwner1(), "/api/v1/obligations/ob-waived/returns",
			http.StatusConflict, "/obligation", "obligation_waived"},
		{"filed without return", f1eOwner1(), "/api/v1/obligations/ob-filed/returns",
			http.StatusConflict, "/obligation", "return_already_exists"},
		{"existing return", f1eOwner1(), "/api/v1/obligations/ob-open/returns",
			http.StatusConflict, "/obligation", "return_already_exists"},
		{"missing obligation", f1eOwner1(), "/api/v1/obligations/ob-missing/returns",
			http.StatusNotFound, "", ""},
		{"other applicant", f1eOwner2(), "/api/v1/obligations/ob-open/returns",
			http.StatusNotFound, "", ""},
		{"staff cannot open", f1eCheckerA(), "/api/v1/obligations/ob-open/returns",
			http.StatusNotFound, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := f1iRequest(t, handler, tc.actor, http.MethodPost, tc.path, "")
			f1iAssertProblem(t, rec, tc.status, tc.pointer, tc.reason)
			if got := f1iSnapshot(t, st); got != before {
				t.Fatalf("%s changed stored state: before=%s after=%s", tc.name, before, got)
			}
		})
	}
	if got := f1iRequest(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/returns/"+opened.Reference, ""); got.Code != http.StatusOK {
		t.Fatalf("read opened return = %d; body=%s", got.Code, got.Body.String())
	}
}

func TestF1iOpenRefusesStaleViewAndMissingDefinition(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-stale")
	f1iSeedObligation(t, st, "typereg-stale", "ob-stale", "2026-12-01", "2027-01-01", "open")
	if _, err := st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		"typereg-stale", filing.ViewStale); err != nil {
		t.Fatalf("mark view stale: %v", err)
	}
	f1iSeedRegistration(t, st, "typereg-nodef")
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-nodef", registration: "typereg-nodef", returnType: "unknown_form",
		periodStart: "2026-12-01", opensOn: "2027-01-01",
		statutory: "2027-01-20", effective: "2027-01-20", state: "open",
	})
	before := f1iSnapshot(t, st)

	stale := f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		"/api/v1/obligations/ob-stale/returns", "")
	f1iAssertProblem(t, stale, http.StatusConflict, "/registration_reference", "registration_view_not_ready")
	missingDef := f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		"/api/v1/obligations/ob-nodef/returns", "")
	f1iAssertProblem(t, missingDef, http.StatusUnprocessableEntity, "/return_type", "definition_not_found")
	if got := f1iSnapshot(t, st); got != before {
		t.Fatalf("refused opens changed state: before=%s after=%s", before, got)
	}
}

func TestF1iReadAndDeleteDraftAuthorization(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1iOpenReturn(t, handler, "ob-1")
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference),
		f1iSaveBody(1, map[string]string{"box_01_std_sales": "250000.00"})), http.StatusOK)
	readPath := "/api/v1/returns/" + opened.Reference

	owner := f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodGet, readPath, ""),
		http.StatusOK)
	if owner.Revision != 2 {
		t.Fatalf("owner read = %+v, want revision 2", owner)
	}
	staff := f1eCheckerA()
	staffRead := f1iDecodeReturn(t, f1iRequest(t, handler, staff, http.MethodGet, readPath, ""),
		http.StatusOK)
	if staffRead.Revision != 2 {
		t.Fatalf("staff read = %+v", staffRead)
	}
	other := f1iCheckerB()
	before := f1iSnapshot(t, st)
	f1iAssertProblem(t, f1iRequest(t, handler, f1eOwner2(), http.MethodGet, readPath, ""),
		http.StatusNotFound, "", "")
	f1iAssertProblem(t, f1iRequest(t, handler, other, http.MethodGet, readPath, ""),
		http.StatusNotFound, "", "")
	f1iAssertProblem(t, f1iRequest(t, handler,
		auth.Principal{ID: "principal-norole"}, http.MethodGet, readPath, ""),
		http.StatusForbidden, "/roles", "role_missing")
	f1iAssertProblem(t, f1iRequest(t, handler,
		auth.Principal{ID: "principal-staff", Roles: []auth.Role{auth.RoleChecker}},
		http.MethodGet, readPath, ""),
		http.StatusForbidden, "/office", "office_scope")
	f1iAssertProblem(t, f1iRequestNoPrincipal(t, handler, http.MethodGet, readPath, ""),
		http.StatusUnauthorized, "", "")
	f1iAssertProblem(t, f1iRequest(t, handler, f1eOwner2(), http.MethodDelete,
		f1iDraftPath(opened.Reference), ""), http.StatusNotFound, "", "")
	f1iAssertProblem(t, f1iRequest(t, handler, f1eCheckerA(), http.MethodDelete,
		f1iDraftPath(opened.Reference), ""), http.StatusNotFound, "", "")
	if got := f1iSnapshot(t, st); got != before {
		t.Fatalf("refused reads/deletes changed state: before=%s after=%s", before, got)
	}

	discarded := f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodDelete,
		f1iDraftPath(opened.Reference), "{}"), http.StatusOK)
	if discarded.Reference != opened.Reference || discarded.State != filing.ReturnStateWithdrawn ||
		len(discarded.Fields) != 0 {
		t.Fatalf("discarded view = %+v, want withdrawn with no fields", discarded)
	}
	if got := f1iSnapshot(t, st); got != "" {
		t.Fatalf("stored returns after discard = %q, want none", got)
	}
	f1iAssertProblem(t, f1iRequest(t, handler, f1eOwner1(), http.MethodGet, readPath, ""),
		http.StatusNotFound, "", "")
	f1iAssertProblem(t, f1iRequest(t, handler, f1eOwner1(), http.MethodDelete,
		f1iDraftPath(opened.Reference), ""), http.StatusNotFound, "", "")
}

func TestF1iPinsDefinitionChosenByPeriodStart(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	pack := f1fTwoVersionPack(t)
	handler := filing.NewReturnHandler(st, pack, f1iClock(), f1oTestOptions()...)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-old", "2026-12-01", "2027-01-01", "open")
	f1iSeedObligation(t, st, "typereg-1", "ob-new", "2027-01-01", "2027-01-01", "open")

	old := f1iOpenReturn(t, handler, "ob-old")
	if old.DefinitionVersion != 1 {
		t.Fatalf("old period definition version = %d, want 1", old.DefinitionVersion)
	}
	f1iAssertProblem(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(old.Reference), `{"revision":1,"fields":{"box_06_extra":"x"}}`),
		http.StatusUnprocessableEntity, "/fields/box_06_extra", "unknown_field")

	fresh := f1iOpenReturn(t, handler, "ob-new")
	if fresh.DefinitionVersion != 2 {
		t.Fatalf("new period definition version = %d, want 2", fresh.DefinitionVersion)
	}
	saved := f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(fresh.Reference),
		`{"revision":1,"fields":{"box_01_std_sales":"1.00","box_06_extra":"x"}}`), http.StatusOK)
	if saved.Revision != 2 || string(saved.Fields["box_06_extra"]) != `"x"` {
		t.Fatalf("new period draft = %+v", saved)
	}
}

func TestF1iConcurrentSavesSameRevisionOneWins(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1iOpenReturn(t, handler, "ob-1")

	start := make(chan struct{})
	recs := make([]*httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	for i, amount := range []string{"100.00", "200.00"} {
		wg.Add(1)
		go func(i int, amount string) {
			defer wg.Done()
			<-start
			recs[i] = f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
				f1iDraftPath(opened.Reference),
				f1iSaveBody(1, map[string]string{"box_01_std_sales": amount}))
		}(i, amount)
	}
	close(start)
	wg.Wait()

	wins, stale := 0, 0
	for _, rec := range recs {
		switch rec.Code {
		case http.StatusOK:
			wins++
		case http.StatusConflict:
			stale++
			f1iAssertProblem(t, rec, http.StatusConflict, "/revision", "stale_revision")
		default:
			t.Fatalf("unexpected race status %d: %s", rec.Code, rec.Body.String())
		}
	}
	if wins != 1 || stale != 1 {
		t.Fatalf("race results wins=%d stale=%d, want one each", wins, stale)
	}
	final := f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/returns/"+opened.Reference, ""), http.StatusOK)
	if final.Revision != 2 || len(final.Fields) != 1 {
		t.Fatalf("final draft = %+v, want revision 2 with one field", final)
	}
}

func TestF1iConcurrentOpensCreateOneReturn(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")

	start := make(chan struct{})
	recs := make([]*httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	for i := range recs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			recs[i] = f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
				"/api/v1/obligations/ob-1/returns", "")
		}(i)
	}
	close(start)
	wg.Wait()
	created, exists := 0, 0
	for _, rec := range recs {
		switch rec.Code {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
			exists++
			f1iAssertProblem(t, rec, http.StatusConflict, "/obligation", "return_already_exists")
		default:
			t.Fatalf("unexpected open race status %d: %s", rec.Code, rec.Body.String())
		}
	}
	if created != 1 || exists != 1 {
		t.Fatalf("open race created=%d exists=%d, want one each", created, exists)
	}
	var rows, drafts int
	if err := st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM tax_return), (SELECT count(*) FROM return_draft)`).
		Scan(&rows, &drafts); err != nil {
		t.Fatalf("count returns: %v", err)
	}
	if rows != 1 || drafts != 1 {
		t.Fatalf("stored returns/drafts = %d/%d, want 1/1", rows, drafts)
	}
}

func TestF1iHandlerMethodsAndMissingPrincipal(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1iOpenReturn(t, handler, "ob-1")

	cases := []struct {
		name   string
		method string
		path   string
		allow  string
	}{
		{"get open", http.MethodGet, "/api/v1/obligations/ob-1/returns", http.MethodPost},
		{"post return", http.MethodPost, "/api/v1/returns/" + opened.Reference, http.MethodGet},
		{"get draft", http.MethodGet, f1iDraftPath(opened.Reference), "PUT, DELETE"},
		{"post draft", http.MethodPost, f1iDraftPath(opened.Reference), "PUT, DELETE"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := f1iRequest(t, handler, f1eOwner1(), tc.method, tc.path, "")
			f1iAssertProblem(t, rec, http.StatusMethodNotAllowed, "", "")
			if got := rec.Header().Get("Allow"); got != tc.allow {
				t.Fatalf("Allow = %q, want %q", got, tc.allow)
			}
		})
	}
	for _, tc := range []struct {
		method string
		target string
	}{
		{http.MethodPost, "/api/v1/obligations/ob-1/returns"},
		{http.MethodGet, "/api/v1/returns/" + opened.Reference},
		{http.MethodPut, f1iDraftPath(opened.Reference)},
		{http.MethodDelete, f1iDraftPath(opened.Reference)},
	} {
		rec := f1iRequestNoPrincipal(t, handler, tc.method, tc.target, `{"revision":1,"fields":{}}`)
		f1iAssertProblem(t, rec, http.StatusUnauthorized, "", "")
	}
	unknown := f1iRequest(t, handler, f1eOwner1(), http.MethodGet, "/api/v1/unknown", "")
	f1iAssertProblem(t, unknown, http.StatusNotFound, "", "")
	malformedOpen := f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		"/api/v1/obligations/ob-1/returns", "{")
	f1iAssertProblem(t, malformedOpen, http.StatusBadRequest, "", "")
	arrayOpen := f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		"/api/v1/obligations/ob-1/returns", "[]")
	f1iAssertProblem(t, arrayOpen, http.StatusBadRequest, "", "")
	malformedDelete := f1iRequest(t, handler, f1eOwner1(), http.MethodDelete,
		f1iDraftPath(opened.Reference), "{")
	f1iAssertProblem(t, malformedDelete, http.StatusBadRequest, "", "")
}
