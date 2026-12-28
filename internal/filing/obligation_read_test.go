package filing_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

var f1eDay = time.Date(2027, 1, 1, 1, 30, 0, 0, time.UTC)

func f1eReadClock() clock.Clock {
	return clock.NewFixedClock(f1eDay)
}

func f1ePack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(f1eReadClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	return pack
}

func f1eOwner1() auth.Principal {
	return auth.Principal{ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}}
}

func f1eOwner2() auth.Principal {
	return auth.Principal{ID: "principal-owner2", Roles: []auth.Role{auth.RoleApplicant}}
}

func f1eCheckerA() auth.Principal {
	return auth.Principal{
		ID: "principal-checker-a", Roles: []auth.Role{auth.RoleChecker},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
}

func f1eHandler(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	pack := f1ePack(t)
	st := openFilingTestStore(t)
	return filing.NewObligationHandler(st, pack, f1eReadClock()), st
}

func insertFilingView(t *testing.T, st *store.Store,
	ref, tin, owner, office, taxType string,
) {
	t.Helper()
	_, err := st.Exec(t.Context(),
		`INSERT INTO registration_view
		 (registration_reference, taxpayer_reference, tin, tax_type, office, segment,
		  owner_principal, parent_state, state, effective_start, frequency,
		  fiscal_year_end, view_state, revision)
		 VALUES ($1, $2, $3, $4, $5, 'small', $6, 'active', 'active', '2026-12-15',
		         'monthly', '12-31', $7, 1)`,
		ref, "taxpayer-"+tin, tin, taxType, office, owner, filing.ViewReady)
	if err != nil {
		t.Fatalf("insert registration view %s: %v", ref, err)
	}
}

type f1eObligation struct {
	ref          string
	registration string
	returnType   string
	periodStart  string
	periodEnd    string
	opensOn      string
	statutory    string
	effective    string
	extended     string
	state        string
	filedReturn  string
	revision     int
}

func insertFilingObligation(t *testing.T, st *store.Store, o f1eObligation) {
	t.Helper()
	if o.returnType == "" {
		o.returnType = "vat_monthly"
	}
	if o.periodEnd == "" {
		start, err := time.Parse(time.DateOnly, o.periodStart)
		if err != nil {
			t.Fatalf("invalid period start %q: %v", o.periodStart, err)
		}
		o.periodEnd = start.AddDate(0, 1, 0).Format(time.DateOnly)
	}
	if o.revision == 0 {
		o.revision = 1
	}
	_, err := st.Exec(t.Context(),
		`INSERT INTO obligation
		 (reference, registration_reference, return_type, period_start, period_end,
		  opens_on, statutory_due_date, effective_due_date, extended_due_date,
		  state, filed_return, revision)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		o.ref, o.registration, o.returnType, o.periodStart, o.periodEnd, o.opensOn,
		o.statutory, o.effective, o.extended, o.state, o.filedReturn, o.revision)
	if err != nil {
		t.Fatalf("insert obligation %s: %v", o.ref, err)
	}
}

type f1eHistory struct {
	obligation string
	sequence   int
	from       string
	to         string
	cause      string
	actor      string
	recorded   time.Time
}

func insertFilingHistory(t *testing.T, st *store.Store, h f1eHistory) {
	t.Helper()
	_, err := st.Exec(t.Context(),
		`INSERT INTO obligation_history
		 (obligation, sequence, from_state, to_state, cause, source_event, actor, recorded_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		h.obligation, h.sequence, h.from, h.to, h.cause, "evt-1", h.actor, h.recorded.UTC())
	if err != nil {
		t.Fatalf("insert obligation history %s/%d: %v", h.obligation, h.sequence, err)
	}
}

func obligationRead(t *testing.T, handler http.Handler, actor auth.Principal,
	method, target string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		method, target, http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func decodeObligationPage(t *testing.T, rec *httptest.ResponseRecorder, want int) filing.ObligationPage {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var page filing.ObligationPage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode obligation page: %v; body=%s", err, rec.Body.String())
	}
	return page
}

func decodeObligationView(t *testing.T, rec *httptest.ResponseRecorder) filing.ObligationView {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var view filing.ObligationView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode obligation view: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func decodeObligationProblem(t *testing.T, rec *httptest.ResponseRecorder,
	want int, pointer, reason string,
) api.Problem {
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
		if len(problem.Errors) == 0 || problem.Errors[0].Pointer != pointer ||
			problem.Errors[0].Reason != reason || problem.Errors[0].Detail == "" {
			t.Fatalf("problem errors = %+v, want %s %s with detail", problem.Errors, pointer, reason)
		}
	}
	return problem
}

func obligationDataSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(),
		`SELECT
		   COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference) FROM obligation o), '') ||
		   '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.obligation, h.sequence)
		             FROM obligation_history h), '') ||
		   '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY v.registration_reference)
		             FROM registration_view v), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("snapshot obligation data: %v", err)
	}
	return snapshot
}

func assertNoObligationWrite(t *testing.T, st *store.Store, before string) {
	t.Helper()
	if after := obligationDataSnapshot(t, st); after != before {
		t.Fatalf("read changed stored data:\nbefore=%s\nafter=%s", before, after)
	}
}

func TestF1eOwnerListsOpenObligationsSortedByEffectiveDueDateWithDaysRemaining(t *testing.T) {
	t.Parallel()
	handler, st := f1eHandler(t)
	insertFilingView(t, st, "typereg-a", "000000001", "principal-owner", "A", "vat")
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-late", registration: "typereg-a", periodStart: "2027-02-01",
		opensOn: "2027-01-01", statutory: "2027-03-20", effective: "2027-03-20", state: "open",
	})
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-mid", registration: "typereg-a", periodStart: "2027-01-01",
		opensOn: "2027-01-01", statutory: "2027-02-20", effective: "2027-02-20", state: "open",
	})
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-early", registration: "typereg-a", periodStart: "2026-12-15",
		opensOn: "2027-01-01", statutory: "2027-01-10", effective: "2027-01-10", state: "scheduled",
	})
	before := obligationDataSnapshot(t, st)
	rec := obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/registrations/typereg-a/obligations")
	page := decodeObligationPage(t, rec, http.StatusOK)
	assertNoObligationWrite(t, st, before)
	if page.ViewStale || page.HasMore || page.NextCursor != "" {
		t.Fatalf("page metadata = stale %v has_more %v cursor %q", page.ViewStale, page.HasMore, page.NextCursor)
	}
	if len(page.Obligations) != 3 {
		t.Fatalf("obligations = %d, want 3: %+v", len(page.Obligations), page.Obligations)
	}
	wantRefs := []string{"ob-early", "ob-mid", "ob-late"}
	wantDays := []int{9, 50, 78}
	for i, item := range page.Obligations {
		if item.Reference != wantRefs[i] {
			t.Fatalf("obligation %d reference = %q, want %q", i, item.Reference, wantRefs[i])
		}
		if item.State != "open" || item.DaysRemaining == nil || *item.DaysRemaining != wantDays[i] ||
			item.DaysOverdue != nil || item.Extended || item.ViewStale ||
			item.TaxType != "vat" || item.ReturnType != "vat_monthly" || item.Revision != 1 {
			t.Fatalf("obligation %d = %+v, want open with days_remaining %d", i, item, wantDays[i])
		}
	}
}

func TestF1eClockStateOpensOnTheDayWithoutWritingAndShowsOverdueExtensionAndReturn(t *testing.T) {
	t.Parallel()
	handler, st := f1eHandler(t)
	insertFilingView(t, st, "typereg-a", "000000001", "principal-owner", "A", "vat")
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-opened", registration: "typereg-a", periodStart: "2026-12-15",
		opensOn: "2027-01-01", statutory: "2027-01-20", effective: "2027-01-20", state: "scheduled",
	})
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-overdue", registration: "typereg-a", periodStart: "2026-11-01", periodEnd: "2026-12-01",
		opensOn: "2026-12-01", statutory: "2026-12-31", effective: "2026-12-31", state: "open",
	})
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-scheduled", registration: "typereg-a", periodStart: "2027-02-01",
		opensOn: "2027-02-01", statutory: "2027-03-20", effective: "2027-03-20", state: "scheduled",
	})
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-filed", registration: "typereg-a", periodStart: "2027-01-01",
		opensOn: "2027-01-01", statutory: "2027-02-20", effective: "2027-02-20",
		state: "filed", filedReturn: "return-1", revision: 3,
	})
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-extended", registration: "typereg-a", periodStart: "2026-12-01", periodEnd: "2027-01-01",
		opensOn: "2027-01-01", statutory: "2027-01-20", effective: "2027-02-19",
		extended: "2027-02-19", state: "overdue",
	})
	insertFilingHistory(t, st, f1eHistory{obligation: "ob-opened", sequence: 1, to: "scheduled",
		cause: "derived", actor: "registry", recorded: f1eDay.Add(-time.Hour)})
	insertFilingHistory(t, st, f1eHistory{obligation: "ob-opened", sequence: 2,
		from: "scheduled", to: "open", cause: "opened", actor: "filing_scheduler", recorded: f1eDay})
	before := obligationDataSnapshot(t, st)
	view := decodeObligationView(t, obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/obligations/ob-opened"))
	assertNoObligationWrite(t, st, before)
	if view.State != "open" || view.DaysRemaining == nil || *view.DaysRemaining != 19 || view.DaysOverdue != nil {
		t.Fatalf("opened obligation = %+v, want open with 19 days remaining", view)
	}
	if len(view.History) != 2 || view.History[0].Sequence != 1 || view.History[1].ToState != "open" ||
		view.History[1].Cause != "opened" || !view.History[1].RecordedAt.Equal(f1eDay) {
		t.Fatalf("history = %+v, want two ordered rows ending open", view.History)
	}

	overdue := decodeObligationView(t, obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/obligations/ob-overdue"))
	if overdue.State != "overdue" || overdue.DaysOverdue == nil || *overdue.DaysOverdue != 1 ||
		overdue.DaysRemaining != nil {
		t.Fatalf("overdue obligation = %+v, want overdue with 1 day overdue", overdue)
	}
	scheduled := decodeObligationView(t, obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/obligations/ob-scheduled"))
	if scheduled.State != "scheduled" || scheduled.DaysRemaining == nil || *scheduled.DaysRemaining != 78 {
		t.Fatalf("scheduled obligation = %+v, want scheduled with 78 days remaining", scheduled)
	}
	filed := decodeObligationView(t, obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/obligations/ob-filed"))
	if filed.State != "filed" || filed.FiledReturn != "return-1" || filed.Revision != 3 ||
		filed.DaysRemaining != nil || filed.DaysOverdue != nil {
		t.Fatalf("filed obligation = %+v, want filed with return reference", filed)
	}
	extended := decodeObligationView(t, obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/obligations/ob-extended"))
	if extended.State != "open" || !extended.Extended || extended.ExtendedDueDate != "2027-02-19" ||
		extended.StatutoryDueDate != "2027-01-20" || extended.EffectiveDueDate != "2027-02-19" ||
		extended.DaysRemaining == nil || *extended.DaysRemaining != 49 {
		t.Fatalf("extended obligation = %+v, want open under extension with 49 days remaining", extended)
	}
}

func TestF1eVisibilityRefusalsAre404AndLeaveStoredDataUnchanged(t *testing.T) {
	t.Parallel()
	handler, st := f1eHandler(t)
	insertFilingView(t, st, "typereg-a", "000000001", "principal-owner", "A", "vat")
	insertFilingView(t, st, "typereg-b", "000000002", "principal-owner2", "B", "vat")
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-a", registration: "typereg-a", periodStart: "2026-12-15",
		opensOn: "2027-01-01", statutory: "2027-01-20", effective: "2027-01-20", state: "open",
	})
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-b", registration: "typereg-b", periodStart: "2026-12-15",
		opensOn: "2027-01-01", statutory: "2027-01-20", effective: "2027-01-20", state: "open",
	})
	before := obligationDataSnapshot(t, st)
	// Owner sees their own taxpayer and registration, and staff in office see it too.
	ownerPage := decodeObligationPage(t, obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/taxpayers/000000001/obligations"), http.StatusOK)
	if len(ownerPage.Obligations) != 1 || ownerPage.Obligations[0].Reference != "ob-a" {
		t.Fatalf("owner taxpayer page = %+v", ownerPage)
	}
	checkerPage := decodeObligationPage(t, obligationRead(t, handler, f1eCheckerA(), http.MethodGet,
		"/api/v1/taxpayers/000000001/obligations"), http.StatusOK)
	if len(checkerPage.Obligations) != 1 || checkerPage.Obligations[0].Reference != "ob-a" {
		t.Fatalf("checker taxpayer page = %+v", checkerPage)
	}
	_ = decodeObligationView(t, obligationRead(t, handler, f1eCheckerA(), http.MethodGet,
		"/api/v1/obligations/ob-a"))

	refusals := []struct {
		name   string
		actor  auth.Principal
		target string
	}{
		{"applicant not owner registration list", f1eOwner2(), "/api/v1/registrations/typereg-a/obligations"},
		{"applicant not owner taxpayer list", f1eOwner2(), "/api/v1/taxpayers/000000001/obligations"},
		{"applicant not owner single", f1eOwner2(), "/api/v1/obligations/ob-a"},
		{"checker office A taxpayer office B", f1eCheckerA(), "/api/v1/taxpayers/000000002/obligations"},
		{"checker office A registration office B", f1eCheckerA(), "/api/v1/registrations/typereg-b/obligations"},
		{"checker office A single office B", f1eCheckerA(), "/api/v1/obligations/ob-b"},
		{"checker wrong segment", auth.Principal{
			ID: "principal-checker-large", Roles: []auth.Role{auth.RoleChecker},
			Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"large"},
		}, "/api/v1/registrations/typereg-a/obligations"},
		{"unknown taxpayer", f1eOwner1(), "/api/v1/taxpayers/999999999/obligations"},
		{"unknown obligation", f1eOwner1(), "/api/v1/obligations/ob-missing"},
	}
	for _, tc := range refusals {
		rec := obligationRead(t, handler, tc.actor, http.MethodGet, tc.target)
		decodeObligationProblem(t, rec, http.StatusNotFound, "", "")
		assertNoObligationWrite(t, st, before)
		if strings.Contains(rec.Body.String(), "typereg") || strings.Contains(rec.Body.String(), "ob-a") {
			t.Fatalf("%s leaked record details: %s", tc.name, rec.Body.String())
		}
	}
}

func TestF1eRoleAndOfficeForbiddenReasonsAndStaleView(t *testing.T) {
	t.Parallel()
	handler, st := f1eHandler(t)
	insertFilingView(t, st, "typereg-a", "000000001", "principal-owner", "A", "vat")
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-a", registration: "typereg-a", periodStart: "2026-12-15",
		opensOn: "2027-01-01", statutory: "2027-01-20", effective: "2027-01-20", state: "open",
	})
	before := obligationDataSnapshot(t, st)
	legal := auth.Principal{
		ID: "principal-legal", Roles: []auth.Role{auth.RoleLegalOfficer},
		Office: "A", Offices: []auth.Office{"A"},
	}
	decodeObligationProblem(t, obligationRead(t, handler, legal, http.MethodGet,
		"/api/v1/registrations/typereg-a/obligations"),
		http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing))
	assertNoObligationWrite(t, st, before)
	unassigned := auth.Principal{
		ID: "principal-maker-unassigned", Roles: []auth.Role{auth.RoleMaker},
		Office: "C", Offices: []auth.Office{"A"},
	}
	decodeObligationProblem(t, obligationRead(t, handler, unassigned, http.MethodGet,
		"/api/v1/taxpayers/000000001/obligations"),
		http.StatusForbidden, "/office", string(domain.ReasonOfficeScope))
	assertNoObligationWrite(t, st, before)

	if _, err := st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		"typereg-a", filing.ViewStale); err != nil {
		t.Fatalf("mark view stale: %v", err)
	}
	before = obligationDataSnapshot(t, st)
	page := decodeObligationPage(t, obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/registrations/typereg-a/obligations"), http.StatusOK)
	if !page.ViewStale || len(page.Obligations) != 1 || !page.Obligations[0].ViewStale {
		t.Fatalf("stale page = %+v, want view_stale on page and item", page)
	}
	item := decodeObligationView(t, obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/obligations/ob-a"))
	if !item.ViewStale {
		t.Fatalf("stale obligation = %+v, want view_stale true", item)
	}
	assertNoObligationWrite(t, st, before)

	if _, err := st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		"typereg-a", filing.ViewBootstrapping); err != nil {
		t.Fatalf("mark view bootstrapping: %v", err)
	}
	before = obligationDataSnapshot(t, st)
	problem := decodeObligationProblem(t, obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/registrations/typereg-a/obligations"),
		http.StatusConflict, "/registration_reference", string(domain.ReasonRegistrationViewNotReady))
	if problem.Title != http.StatusText(http.StatusConflict) {
		t.Fatalf("conflict title = %q", problem.Title)
	}
	decodeObligationProblem(t, obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/registrations/typereg-missing/obligations"),
		http.StatusConflict, "/registration_reference", string(domain.ReasonRegistrationViewNotReady))
	decodeObligationProblem(t, obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/taxpayers/000000001/obligations"),
		http.StatusConflict, "/registration_reference", string(domain.ReasonRegistrationViewNotReady))
	decodeObligationProblem(t, obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/obligations/ob-a"),
		http.StatusConflict, "/registration_reference", string(domain.ReasonRegistrationViewNotReady))
	assertNoObligationWrite(t, st, before)
}

func TestF1eFiltersPagingAndQueryValidation(t *testing.T) {
	t.Parallel()
	handler, st := f1eHandler(t)
	seedF1eFilterObligations(t, st)
	before := obligationDataSnapshot(t, st)
	assertF1eFilterCases(t, handler, st, before)
	assertF1ePaging(t, handler, before)
	assertF1eInvalidQueries(t, handler, st, before)
	capped := decodeObligationPage(t, obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/taxpayers/000000001/obligations?limit=999"), http.StatusOK)
	if len(capped.Obligations) != 5 {
		t.Fatalf("capped limit returned %d obligations, want all 5", len(capped.Obligations))
	}
}

func seedF1eFilterObligations(t *testing.T, st *store.Store) {
	t.Helper()
	insertFilingView(t, st, "typereg-vat", "000000001", "principal-owner", "A", "vat")
	insertFilingView(t, st, "typereg-income", "000000001", "principal-owner", "A", "income_tax")
	for _, o := range []f1eObligation{
		{ref: "ob-1", registration: "typereg-vat", periodStart: "2026-10-01", periodEnd: "2026-11-01",
			opensOn: "2026-11-01", statutory: "2026-11-20", effective: "2026-11-20", state: "open"},
		{ref: "ob-2", registration: "typereg-vat", periodStart: "2026-11-01", periodEnd: "2026-12-01",
			opensOn: "2026-12-01", statutory: "2026-12-20", effective: "2026-12-20", state: "open"},
		{ref: "ob-3", registration: "typereg-vat", periodStart: "2026-12-15", periodEnd: "2027-01-01",
			opensOn: "2027-01-01", statutory: "2027-01-20", effective: "2027-01-20", state: "scheduled"},
		{ref: "ob-4", registration: "typereg-vat", periodStart: "2027-01-01", periodEnd: "2027-02-01",
			opensOn: "2027-02-01", statutory: "2027-02-20", effective: "2027-02-20", state: "scheduled"},
		{ref: "ob-5", registration: "typereg-income", returnType: "income_annual",
			periodStart: "2026-01-01", periodEnd: "2027-01-01", opensOn: "2027-01-01",
			statutory: "2027-07-30", effective: "2027-07-30", state: "scheduled"},
	} {
		insertFilingObligation(t, st, o)
	}
	insertFilingHistory(t, st, f1eHistory{obligation: "ob-3", sequence: 1, to: "scheduled",
		cause: "derived", actor: "registry", recorded: f1eDay.Add(-time.Hour)})
}

func assertF1eFilterCases(t *testing.T, handler http.Handler, st *store.Store, before string) {
	t.Helper()
	all := decodeObligationPage(t, obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/taxpayers/000000001/obligations"), http.StatusOK)
	if len(all.Obligations) != 5 || all.Obligations[0].Reference != "ob-1" || all.Obligations[4].Reference != "ob-5" {
		t.Fatalf("all taxpayer obligations = %+v", all.Obligations)
	}
	if all.Obligations[3].History != nil || all.Obligations[4].History != nil {
		t.Fatalf("list obligations carried history: %+v", all.Obligations[3].History)
	}
	assertNoObligationWrite(t, st, before)

	cases := []f1eFilterCase{
		{name: "state overdue", query: "?state=overdue", refs: []string{"ob-1", "ob-2"}, status: http.StatusOK},
		{name: "state open", query: "?state=open", refs: []string{"ob-3", "ob-5"}, status: http.StatusOK},
		{name: "state scheduled", query: "?state=scheduled", refs: []string{"ob-4"}, status: http.StatusOK},
		{name: "tax type vat", query: "?tax_type=vat", refs: []string{"ob-1", "ob-2", "ob-3", "ob-4"}, status: http.StatusOK},
		{name: "tax type income", query: "?tax_type=income_tax", refs: []string{"ob-5"}, status: http.StatusOK},
		{name: "due before", query: "?due_before=2027-01-01", refs: []string{"ob-1", "ob-2"}, status: http.StatusOK},
		{name: "due after", query: "?due_after=2027-02-19", refs: []string{"ob-4", "ob-5"}, status: http.StatusOK},
		{name: "combined", query: "?tax_type=vat&state=overdue&due_after=2026-11-25", refs: []string{"ob-2"}, status: http.StatusOK},
		{name: "no match", query: "?state=filed", status: http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertF1eFilterCase(t, handler, st, before, tc)
		})
	}
}

type f1eFilterCase struct {
	name   string
	query  string
	refs   []string
	stale  bool
	status int
}

func assertF1eFilterCase(t *testing.T, handler http.Handler, st *store.Store, before string,
	tc f1eFilterCase,
) {
	t.Helper()
	rec := obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/taxpayers/000000001/obligations"+tc.query)
	page := decodeObligationPage(t, rec, tc.status)
	if page.ViewStale != tc.stale {
		t.Fatalf("view_stale = %v, want %v", page.ViewStale, tc.stale)
	}
	got := make([]string, 0, len(page.Obligations))
	for _, item := range page.Obligations {
		got = append(got, item.Reference)
	}
	if strings.Join(got, ",") != strings.Join(tc.refs, ",") {
		t.Fatalf("references = %v, want %v", got, tc.refs)
	}
	assertNoObligationWrite(t, st, before)
}

func assertF1ePaging(t *testing.T, handler http.Handler, before string) {
	t.Helper()
	first := decodeObligationPage(t, obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/taxpayers/000000001/obligations?limit=2"), http.StatusOK)
	if len(first.Obligations) != 2 || !first.HasMore || first.NextCursor == "" {
		t.Fatalf("first page = %+v, want 2 rows and next_cursor", first)
	}
	second := decodeObligationPage(t, obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/taxpayers/000000001/obligations?limit=2&cursor="+first.NextCursor), http.StatusOK)
	if len(second.Obligations) != 2 || !second.HasMore || second.NextCursor == "" {
		t.Fatalf("second page = %+v", second)
	}
	third := decodeObligationPage(t, obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/taxpayers/000000001/obligations?limit=2&cursor="+second.NextCursor), http.StatusOK)
	if len(third.Obligations) != 1 || third.HasMore || third.NextCursor != "" ||
		third.Obligations[0].Reference != "ob-5" {
		t.Fatalf("third page = %+v, want final ob-5", third)
	}
	seen := map[string]bool{}
	for _, item := range append(append(first.Obligations, second.Obligations...), third.Obligations...) {
		if seen[item.Reference] {
			t.Fatalf("paging repeated %s while before=%s", item.Reference, before)
		}
		seen[item.Reference] = true
	}
	if len(seen) != 5 {
		t.Fatalf("paging saw %d distinct obligations, want 5", len(seen))
	}
}

func assertF1eInvalidQueries(t *testing.T, handler http.Handler, st *store.Store, before string) {
	t.Helper()
	invalid := []struct {
		query   string
		pointer string
		reason  string
		want    int
	}{
		{"?state=bogus", "/state", "unknown_code", 1},
		{"?tax_type=bogus", "/tax_type", "unknown_code", 1},
		{"?due_before=not-a-date", "/due_before", "invalid_format", 1},
		{"?due_after=not-a-date", "/due_after", "invalid_format", 1},
		{"?limit=0", "/limit", "invalid_format", 1},
		{"?limit=abc", "/limit", "invalid_format", 1},
		{"?cursor=not-base64!", "/cursor", "invalid_format", 1},
		{"?state=bogus&due_before=bad", "/state", "unknown_code", 2},
	}
	for _, tc := range invalid {
		rec := obligationRead(t, handler, f1eOwner1(), http.MethodGet,
			"/api/v1/taxpayers/000000001/obligations"+tc.query)
		problem := decodeObligationProblem(t, rec, http.StatusUnprocessableEntity, "", "")
		if len(problem.Errors) != tc.want || problem.Errors[0].Pointer != tc.pointer ||
			problem.Errors[0].Reason != tc.reason || problem.Errors[0].Detail == "" {
			t.Fatalf("query %s errors = %+v, want %d issue(s) starting %s %s",
				tc.query, problem.Errors, tc.want, tc.pointer, tc.reason)
		}
		assertNoObligationWrite(t, st, before)
	}
}

func TestF1eHandlerMethodsAndMissingPrincipal(t *testing.T) {
	t.Parallel()
	handler, _ := f1eHandler(t)
	rec := obligationRead(t, handler, f1eOwner1(), http.MethodPost, "/api/v1/obligations/ob-a")
	decodeObligationProblem(t, rec, http.StatusMethodNotAllowed, "", "")
	if rec.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("Allow = %q, want GET", rec.Header().Get("Allow"))
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"/api/v1/obligations/ob-a", http.NoBody)
	unauth := httptest.NewRecorder()
	handler.ServeHTTP(unauth, req)
	decodeObligationProblem(t, unauth, http.StatusUnauthorized, "", "")
	missing := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"/api/v1/unknown/path", http.NoBody)
	notFound := httptest.NewRecorder()
	handler.ServeHTTP(notFound, missing)
	decodeObligationProblem(t, notFound, http.StatusNotFound, "", "")
}

func TestF1eSingleObligationHistoryIsOrderedAndExact(t *testing.T) {
	t.Parallel()
	handler, st := f1eHandler(t)
	insertFilingView(t, st, "typereg-a", "000000001", "principal-owner", "A", "vat")
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-a", registration: "typereg-a", periodStart: "2026-12-15",
		opensOn: "2027-01-01", statutory: "2027-01-20", effective: "2027-01-20", state: "open",
	})
	firstAt := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	secondAt := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	insertFilingHistory(t, st, f1eHistory{obligation: "ob-a", sequence: 1, to: "scheduled",
		cause: "derived", actor: "registry", recorded: firstAt})
	insertFilingHistory(t, st, f1eHistory{obligation: "ob-a", sequence: 2,
		from: "scheduled", to: "open", cause: "opened", actor: "filing_scheduler", recorded: secondAt})
	view := decodeObligationView(t, obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/obligations/ob-a"))
	if len(view.History) != 2 {
		t.Fatalf("history rows = %d, want 2", len(view.History))
	}
	if view.History[0].Sequence != 1 || view.History[0].FromState != "" ||
		view.History[0].ToState != "scheduled" || view.History[0].Cause != "derived" ||
		view.History[0].Actor != "registry" || view.History[0].SourceEvent != "evt-1" ||
		!view.History[0].RecordedAt.Equal(firstAt) {
		t.Fatalf("first history row = %+v", view.History[0])
	}
	if view.History[1].Sequence != 2 || view.History[1].FromState != "scheduled" ||
		view.History[1].ToState != "open" || view.History[1].Cause != "opened" ||
		!view.History[1].RecordedAt.Equal(secondAt) {
		t.Fatalf("second history row = %+v", view.History[1])
	}
}
