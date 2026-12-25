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
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const f6eConsistentContent = `{"fields":{"box_01_std_sales":50000000,` +
	`"box_02_output_vat":5000000,"box_03_input_vat":0,` +
	`"box_04_import_vat":0,"box_05_net_tax_due":5000000},"nil":false}`

var f6eDay = time.Date(2027, time.May, 22, 12, 0, 0, 0, time.UTC)

func f6eOfficerA() auth.Principal {
	return auth.Principal{
		ID: "principal-enforcement-a", Roles: []auth.Role{auth.RoleEnforcementOfficer},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
}

func f6eManagerA() auth.Principal {
	return auth.Principal{
		ID: "principal-enforcement-manager-a", Roles: []auth.Role{auth.RoleEnforcementManager},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
}

func f6eOfficerB() auth.Principal {
	return auth.Principal{
		ID: "principal-enforcement-b", Roles: []auth.Role{auth.RoleEnforcementOfficer},
		Office: "B", Offices: []auth.Office{"B"}, Segments: []string{"small"},
	}
}

func f6eApplicant() auth.Principal {
	return auth.Principal{ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}}
}

type f6eFixture struct {
	t       *testing.T
	st      *store.Store
	pack    *countrypack.Pack
	clock   *dailyTestClock
	handler http.Handler
}

func newF6eFixture(t *testing.T, now time.Time) *f6eFixture {
	t.Helper()
	c := newDailyTestClock(now)
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	st := openFilingTestStore(t)
	return &f6eFixture{
		t: t, st: st, pack: pack, clock: c,
		handler: filing.NewDeemedAssessmentHandler(st, pack, c),
	}
}

func (f *f6eFixture) seedRegistration(ref, tin string) {
	f.t.Helper()
	insertFilingView(f.t, f.st, ref, tin, "principal-owner", "A", "vat")
}

func (f *f6eFixture) seedObligation(ref, returnType, periodStart, opensOn, due, state string) {
	f.t.Helper()
	insertFilingObligation(f.t, f.st, f1eObligation{
		ref: ref, registration: "typereg-a", returnType: returnType,
		periodStart: periodStart, opensOn: opensOn, statutory: due,
		effective: due, state: state,
	})
	if state == filing.ObligationEscalated {
		if _, err := f.st.Exec(f.t.Context(),
			`UPDATE obligation SET escalated_on = '2027-05-22' WHERE reference = $1`, ref); err != nil {
			f.t.Fatalf("mark obligation %s escalated: %v", ref, err)
		}
	}
}

func (f *f6eFixture) seedStandingReturn(obligationRef, returnRef, state string) {
	f.t.Helper()
	_, err := f.st.Exec(f.t.Context(),
		`INSERT INTO tax_return
		 (reference, obligation, registration_reference, return_type,
		  standing_version, latest_version_no, revision)
		 VALUES ($1, $2, 'typereg-a', 'vat_monthly', 1, 1, 1)`,
		returnRef, obligationRef)
	if err != nil {
		f.t.Fatalf("insert tax return %s: %v", returnRef, err)
	}
	_, err = f.st.Exec(f.t.Context(),
		`INSERT INTO return_version
		 ("return", version_no, kind, state, channel, definition_code,
		  definition_version, content, content_digest, nil, submitted_by,
		  filed_at, filed_on, revision)
		 VALUES ($1, 1, 'original', $2, 'api', 'vat_monthly', 1, $3::jsonb,
		         repeat('a', 64), false, 'principal-owner',
		         '2027-01-15T10:00:00Z', '2027-01-15', 1)`,
		returnRef, state, f6eConsistentContent)
	if err != nil {
		f.t.Fatalf("insert return version %s: %v", returnRef, err)
	}
}

func (f *f6eFixture) seedPostedPrior() {
	f.t.Helper()
	f.seedObligation("ob-prior", "vat_monthly", "2026-12-01",
		"2027-01-01", "2027-01-20", "filed")
	f.seedStandingReturn("ob-prior", "return-prior", "posted")
}

func (f *f6eFixture) seedEscalatedCurrent() {
	f.t.Helper()
	f.seedRegistration("typereg-a", "000000001")
	f.seedObligation("ob-jan", "vat_monthly", "2027-01-01",
		"2027-02-01", "2027-02-20", filing.ObligationEscalated)
}

func f6eSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(),
		`SELECT
		   COALESCE((SELECT string_agg(to_jsonb(r)::text, ',' ORDER BY r.reference)
		             FROM request r), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.request, h.sequence)
		             FROM request_history h), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(d)::text, ',' ORDER BY d.request)
		             FROM deemed_assessment d), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		             FROM obligation o), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(t)::text, ',' ORDER BY t.reference)
		             FROM tax_return t), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY v."return", v.version_no)
		             FROM return_version v), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("snapshot deemed assessment state: %v", err)
	}
	return snapshot
}

func assertF6eUnchanged(t *testing.T, st *store.Store, before string) {
	t.Helper()
	if after := f6eSnapshot(t, st); after != before {
		t.Fatalf("refusal changed stored state:\nbefore=%s\nafter=%s", before, after)
	}
}

func decodeF6eView(t *testing.T, rec *httptest.ResponseRecorder, want int) filing.DeemedAssessmentView {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var view filing.DeemedAssessmentView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode deemed assessment view: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func decodeF6eBaseline(t *testing.T, rec *httptest.ResponseRecorder) filing.DeemedBaselineView {
	t.Helper()
	const want = http.StatusOK
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
	var view filing.DeemedBaselineView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode deemed baseline view: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func decodeF6eProblem(t *testing.T, rec *httptest.ResponseRecorder, want int,
	pointer, reason string,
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
	if pointer != "" && (len(problem.Errors) != 1 || problem.Errors[0].Pointer != pointer ||
		problem.Errors[0].Reason != reason || problem.Errors[0].Detail == "") {
		t.Fatalf("problem errors = %+v, want one %s %s issue with detail",
			problem.Errors, pointer, reason)
	}
}

func (f *f6eFixture) call(actor auth.Principal, method, target, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f2fCall(f.t, f.handler, actor, method, target, body)
}

func (f *f6eFixture) create(amount, basis string) filing.DeemedAssessmentView {
	f.t.Helper()
	body, err := json.Marshal(map[string]any{
		"obligation": "ob-jan", "amount": amount, "basis": basis,
	})
	if err != nil {
		f.t.Fatalf("encode create body: %v", err)
	}
	return decodeF6eView(f.t, f.call(f6eOfficerA(), http.MethodPost,
		filing.DeemedAssessmentsPath, string(body)), http.StatusCreated)
}

func TestF6eBaselineReturnsPriorPeriodStandingContentThroughHTTP(t *testing.T) {
	t.Parallel()
	f := newF6eFixture(t, f6eDay)
	f.seedEscalatedCurrent()
	f.seedPostedPrior()
	before := f6eSnapshot(t, f.st)

	rec := f.call(f6eOfficerA(), http.MethodGet,
		"/api/v1/obligations/ob-jan/deemed-baseline", "")
	view := decodeF6eBaseline(t, rec)
	if view.Obligation != "ob-jan" || view.ReturnType != "vat_monthly" ||
		view.TaxType != "vat" || view.PeriodStart != "2027-01-01" ||
		view.PeriodEnd != "2027-02-01" || !view.Eligible ||
		view.NotEligibleReason != "" {
		t.Fatalf("baseline header = %+v", view)
	}
	if view.PriorPeriodStart != "2026-12-01" || view.PriorPeriodEnd != "2027-01-01" ||
		view.BaselineReturn != "return-prior" || view.BaselineVersion != 1 ||
		view.Digest != strings.Repeat("a", 64) || view.FiledOn != "2027-01-15" ||
		view.Content == nil {
		t.Fatalf("baseline = %+v, want posted prior return content", view)
	}
	if string(view.Content.Fields["box_05_net_tax_due"]) != `"50000.00"` ||
		string(view.Content.Fields["box_01_std_sales"]) != `"500000.00"` {
		t.Fatalf("baseline content fields = %+v", view.Content.Fields)
	}
	assertF6eUnchanged(t, f.st, before)

	manager := decodeF6eBaseline(t, f.call(f6eManagerA(), http.MethodGet,
		"/api/v1/obligations/ob-jan/deemed-baseline", ""))
	if !manager.Eligible || manager.BaselineReturn != "return-prior" {
		t.Fatalf("manager baseline = %+v, want eligible prior return", manager)
	}
}

func TestF6eDraftDeemedAssessmentAndSendMovesToProposed(t *testing.T) {
	t.Parallel()
	f := newF6eFixture(t, f6eDay)
	f.seedEscalatedCurrent()
	f.seedPostedPrior()

	view := f.create("50000.00", filing.DeemedBasisPriorPeriod)
	if view.Reference == "" || !strings.HasPrefix(view.Reference, "request-") ||
		view.State != filing.RequestStateDraft || view.Revision != 1 ||
		view.Obligation != "ob-jan" || view.ReturnType != "vat_monthly" ||
		view.Amount != "50000.00" || view.Basis != filing.DeemedBasisPriorPeriod ||
		view.BaselineReturn != "return-prior" || view.BaselineVersion != 1 {
		t.Fatalf("draft view = %+v", view)
	}
	if string(view.Content.Fields["box_05_net_tax_due"]) != `"50000.00"` ||
		view.Computed["box_05_net_tax_due"] != "50000.00" ||
		view.Computed["box_02_output_vat"] != "50000.00" {
		t.Fatalf("draft valuation = content %+v computed %+v", view.Content.Fields, view.Computed)
	}
	if len(view.History) != 1 {
		t.Fatalf("draft history = %+v, want one draft row", view.History)
	}
	assertF6eRequestRow(t, f.st, view.Reference, filing.RequestStateDraft, 1)
	assertF6eHistory(t, f.st, view.Reference, 1, "", filing.RequestStateDraft, "draft")
	assertF6eDeemedRow(t, f.st, view.Reference, filing.DeemedBasisPriorPeriod,
		"return-prior", 1, "50000.00")

	updated := decodeF6eView(t, f.call(f6eOfficerA(), http.MethodPut,
		"/api/v1/deemed-assessments/"+view.Reference,
		`{"revision":1,"amount":"55000.00","basis":"prior_period","reason":"Updated estimate"}`),
		http.StatusOK)
	if updated.State != filing.RequestStateDraft || updated.Revision != 2 ||
		updated.Amount != "55000.00" || updated.Reason != "Updated estimate" ||
		string(updated.Content.Fields["box_05_net_tax_due"]) != `"55000.00"` {
		t.Fatalf("updated draft = %+v", updated)
	}
	assertF6eHistoryCount(t, f.st, view.Reference, 1)
	assertF6eDeemedRow(t, f.st, view.Reference, filing.DeemedBasisPriorPeriod,
		"return-prior", 1, "55000.00")

	beforeStale := f6eSnapshot(t, f.st)
	stale := f.call(f6eOfficerA(), http.MethodPut,
		"/api/v1/deemed-assessments/"+view.Reference,
		`{"revision":1,"amount":"56000.00","basis":"prior_period"}`)
	decodeF6eProblem(t, stale, http.StatusConflict, "/revision",
		"stale_revision")
	assertF6eUnchanged(t, f.st, beforeStale)

	submitted := decodeF6eView(t, f.call(f6eOfficerA(), http.MethodPost,
		"/api/v1/deemed-assessments/"+view.Reference+"/submission", ""),
		http.StatusOK)
	if submitted.State != filing.RequestStateProposed || submitted.Revision != 3 ||
		submitted.Amount != "55000.00" || len(submitted.History) != 2 {
		t.Fatalf("submitted deemed assessment = %+v", submitted)
	}
	assertF6eRequestRow(t, f.st, view.Reference, filing.RequestStateProposed, 3)
	assertF6eHistoryCount(t, f.st, view.Reference, 2)
	assertF6eHistory(t, f.st, view.Reference, 2, filing.RequestStateDraft,
		filing.RequestStateProposed, "proposed")
	assertF6ePinnedSchedule(t, f.st, view.Reference)
	assertF6eObligationUnchanged(t, f.st, "ob-jan", filing.ObligationEscalated, 1)

	beforeRepeat := f6eSnapshot(t, f.st)
	repeat := f.call(f6eOfficerA(), http.MethodPost,
		"/api/v1/deemed-assessments/"+view.Reference+"/submission", "")
	decodeF6eProblem(t, repeat, http.StatusConflict, "/request", "invalid_state")
	assertF6eUnchanged(t, f.st, beforeRepeat)
}

func TestF6eNoPriorPeriodAndManualEstimateRequireEstimateBasisOnSend(t *testing.T) {
	t.Parallel()
	f := newF6eFixture(t, f6eDay)
	f.seedEscalatedCurrent()

	draft := f.create("12000.00", filing.DeemedBasisPriorPeriod)
	if draft.BaselineReturn != "" || draft.BaselineVersion != 0 {
		t.Fatalf("draft without prior baseline = %+v", draft)
	}
	before := f6eSnapshot(t, f.st)
	refused := f.call(f6eOfficerA(), http.MethodPost,
		"/api/v1/deemed-assessments/"+draft.Reference+"/submission", "")
	decodeF6eProblem(t, refused, http.StatusUnprocessableEntity, "/basis",
		"estimate_basis_required")
	assertF6eUnchanged(t, f.st, before)
	assertF6eRequestRow(t, f.st, draft.Reference, filing.RequestStateDraft, 1)

	updated := decodeF6eView(t, f.call(f6eOfficerA(), http.MethodPut,
		"/api/v1/deemed-assessments/"+draft.Reference,
		`{"revision":1,"amount":"12000.00","basis":"manual_estimate",
		  "reason":"Estimated from prior year bank deposits"}`), http.StatusOK)
	if updated.Basis != filing.DeemedBasisManualEstimate || updated.Revision != 2 ||
		updated.Reason != "Estimated from prior year bank deposits" {
		t.Fatalf("manual draft = %+v", updated)
	}
	submitted := decodeF6eView(t, f.call(f6eOfficerA(), http.MethodPost,
		"/api/v1/deemed-assessments/"+draft.Reference+"/submission", ""),
		http.StatusOK)
	if submitted.State != filing.RequestStateProposed ||
		submitted.Basis != filing.DeemedBasisManualEstimate {
		t.Fatalf("submitted manual estimate = %+v", submitted)
	}

	f.seedObligation("ob-feb", "vat_monthly", "2027-02-01",
		"2027-03-01", "2027-03-20", filing.ObligationEscalated)
	manualBody := `{"obligation":"ob-feb","amount":"9000.00","basis":"manual_estimate"}`
	manual := decodeF6eView(t, f.call(f6eOfficerA(), http.MethodPost,
		filing.DeemedAssessmentsPath, manualBody), http.StatusCreated)
	beforeManual := f6eSnapshot(t, f.st)
	unreasoned := f.call(f6eOfficerA(), http.MethodPost,
		"/api/v1/deemed-assessments/"+manual.Reference+"/submission", "")
	decodeF6eProblem(t, unreasoned, http.StatusUnprocessableEntity, "/basis",
		"estimate_basis_required")
	assertF6eUnchanged(t, f.st, beforeManual)
}

func TestF6eRefusesDeemedIneligibleTypesActualReturnAndOpenRequest(t *testing.T) {
	t.Parallel()
	f := newF6eFixture(t, f6eDay)
	f.seedRegistration("typereg-a", "000000001")
	f.seedObligation("ob-paye", "paye_monthly", "2027-01-01",
		"2027-02-01", "2027-02-20", filing.ObligationEscalated)
	f.seedObligation("ob-jan", "vat_monthly", "2027-01-01",
		"2027-02-01", "2027-02-20", filing.ObligationEscalated)
	f.seedObligation("ob-feb", "vat_monthly", "2027-02-01",
		"2027-03-01", "2027-03-20", filing.ObligationEscalated)
	f.seedObligation("ob-future", "vat_monthly", "2027-05-01",
		"2027-05-01", "2027-06-20", filing.ObligationOpen)

	before := f6eSnapshot(t, f.st)
	ineligible := f.call(f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath,
		`{"obligation":"ob-paye","amount":"1000.00","basis":"manual_estimate","reason":"Estimate"}`)
	decodeF6eProblem(t, ineligible, http.StatusConflict, "/obligation", "deemed_not_eligible")
	assertF6eUnchanged(t, f.st, before)

	notOverdue := f.call(f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath,
		`{"obligation":"ob-future","amount":"1000.00","basis":"manual_estimate","reason":"Estimate"}`)
	decodeF6eProblem(t, notOverdue, http.StatusConflict, "/obligation", "deemed_not_eligible")
	assertF6eUnchanged(t, f.st, before)

	f.seedStandingReturn("ob-jan", "return-jan", "submitted")
	beforeActual := f6eSnapshot(t, f.st)
	actual := f.call(f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath,
		`{"obligation":"ob-jan","amount":"50000.00","basis":"prior_period"}`)
	decodeF6eProblem(t, actual, http.StatusConflict, "/obligation", "actual_return_exists")
	assertF6eUnchanged(t, f.st, beforeActual)

	draftBody := `{"obligation":"ob-feb","amount":"1000.00","basis":"manual_estimate","reason":"Estimate"}`
	draft := decodeF6eView(t, f.call(f6eOfficerA(), http.MethodPost,
		filing.DeemedAssessmentsPath, draftBody), http.StatusCreated)
	beforeOpen := f6eSnapshot(t, f.st)
	second := f.call(f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath,
		draftBody)
	decodeF6eProblem(t, second, http.StatusConflict, "/obligation", "request_already_open")
	assertF6eUnchanged(t, f.st, beforeOpen)
	if draft.State != filing.RequestStateDraft {
		t.Fatalf("first draft state = %q, want draft", draft.State)
	}

	f.seedObligation("ob-pack-off", "vat_monthly", "2027-03-01",
		"2027-04-01", "2027-04-20", filing.ObligationEscalated)
	for i := range f.pack.Filing.ReturnTypes {
		if f.pack.Filing.ReturnTypes[i].Code == "vat_monthly" {
			f.pack.Filing.ReturnTypes[i].DeemedEligible = false
		}
	}
	beforePackOff := f6eSnapshot(t, f.st)
	packOff := f.call(f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath,
		`{"obligation":"ob-pack-off","amount":"1000.00","basis":"manual_estimate","reason":"Estimate"}`)
	decodeF6eProblem(t, packOff, http.StatusConflict, "/obligation", "deemed_not_eligible")
	assertF6eUnchanged(t, f.st, beforePackOff)

	for i := range f.pack.Filing.ReturnTypes {
		if f.pack.Filing.ReturnTypes[i].Code == "paye_monthly" {
			f.pack.Filing.ReturnTypes[i].DeemedEligible = true
		}
	}
	filtered := f.pack.Filing.Definitions[:0]
	for _, def := range f.pack.Filing.Definitions {
		if def.ReturnType != "paye_monthly" {
			filtered = append(filtered, def)
		}
	}
	f.pack.Filing.Definitions = filtered
	beforeNoDefinition := f6eSnapshot(t, f.st)
	noDefinition := f.call(f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath,
		`{"obligation":"ob-paye","amount":"1000.00","basis":"manual_estimate","reason":"Estimate"}`)
	decodeF6eProblem(t, noDefinition, http.StatusUnprocessableEntity, "/return_type",
		"definition_not_found")
	assertF6eUnchanged(t, f.st, beforeNoDefinition)
}

func TestF6eAcceptsOverdueNotEscalatedBecausePackSetsEligibility(t *testing.T) {
	t.Parallel()
	clock := newDailyTestClock(time.Date(2027, time.March, 2, 12, 0, 0, 0, time.UTC))
	pack, err := countrypack.Default(clock)
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	st := openFilingTestStore(t)
	handler := filing.NewDeemedAssessmentHandler(st, pack, clock)
	insertFilingView(t, st, "typereg-a", "000000001", "principal-owner", "A", "vat")
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-jan", registration: "typereg-a", returnType: "vat_monthly",
		periodStart: "2027-01-01", opensOn: "2027-02-01",
		statutory: "2027-02-20", effective: "2027-02-20",
		state: filing.ObligationOverdue,
	})
	rec := f2fCall(t, handler, f6eOfficerA(), http.MethodPost,
		filing.DeemedAssessmentsPath,
		`{"obligation":"ob-jan","amount":"15000.00","basis":"manual_estimate","reason":"Ten days overdue"}`)
	view := decodeF6eView(t, rec, http.StatusCreated)
	if view.State != filing.RequestStateDraft || view.Basis != filing.DeemedBasisManualEstimate {
		t.Fatalf("overdue draft = %+v", view)
	}
}

func TestF6eDeemedInputRefusalsAndRoleScopeLeaveStateUnchanged(t *testing.T) {
	t.Parallel()
	f := newF6eFixture(t, f6eDay)
	f.seedEscalatedCurrent()
	f.seedPostedPrior()
	before := f6eSnapshot(t, f.st)

	cases := []struct {
		name    string
		actor   auth.Principal
		method  string
		target  string
		body    string
		status  int
		pointer string
		reason  string
	}{
		{"applicant create", f6eApplicant(), http.MethodPost, filing.DeemedAssessmentsPath,
			`{"obligation":"ob-jan","amount":"100.00","basis":"prior_period"}`,
			http.StatusForbidden, "/roles", "role_missing"},
		{"manager create", f6eManagerA(), http.MethodPost, filing.DeemedAssessmentsPath,
			`{"obligation":"ob-jan","amount":"100.00","basis":"prior_period"}`,
			http.StatusForbidden, "/roles", "role_missing"},
		{"other office create", f6eOfficerB(), http.MethodPost, filing.DeemedAssessmentsPath,
			`{"obligation":"ob-jan","amount":"100.00","basis":"prior_period"}`,
			http.StatusForbidden, "/office", "office_scope"},
		{"applicant baseline", f6eApplicant(), http.MethodGet,
			"/api/v1/obligations/ob-jan/deemed-baseline", "",
			http.StatusForbidden, "/roles", "role_missing"},
		{"other office baseline", f6eOfficerB(), http.MethodGet,
			"/api/v1/obligations/ob-jan/deemed-baseline", "",
			http.StatusForbidden, "/office", "office_scope"},
		{"applicant update", f6eApplicant(), http.MethodPut,
			filing.DeemedAssessmentsPath + "/request-x",
			`{"revision":1,"amount":"100.00","basis":"prior_period"}`,
			http.StatusForbidden, "/roles", "role_missing"},
		{"applicant submit", f6eApplicant(), http.MethodPost,
			filing.DeemedAssessmentsPath + "/request-x/submission", "",
			http.StatusForbidden, "/roles", "role_missing"},
		{"missing amount", f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath,
			`{"obligation":"ob-jan","basis":"prior_period"}`,
			http.StatusUnprocessableEntity, "/amount", "required"},
		{"blank amount", f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath,
			`{"obligation":"ob-jan","amount":"  ","basis":"prior_period"}`,
			http.StatusUnprocessableEntity, "/amount", "required"},
		{"negative amount", f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath,
			`{"obligation":"ob-jan","amount":"-1.00","basis":"prior_period"}`,
			http.StatusUnprocessableEntity, "/amount", "negative_not_allowed"},
		{"malformed amount", f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath,
			`{"obligation":"ob-jan","amount":"abc","basis":"prior_period"}`,
			http.StatusUnprocessableEntity, "/amount", "invalid_format"},
		{"excess money precision", f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath,
			`{"obligation":"ob-jan","amount":"1.005","basis":"prior_period"}`,
			http.StatusUnprocessableEntity, "/amount", "invalid_format"},
		{"missing basis", f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath,
			`{"obligation":"ob-jan","amount":"100.00"}`,
			http.StatusUnprocessableEntity, "/basis", "required"},
		{"unknown basis", f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath,
			`{"obligation":"ob-jan","amount":"100.00","basis":"guess"}`,
			http.StatusUnprocessableEntity, "/basis", "not_a_choice"},
		{"long reason", f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath,
			`{"obligation":"ob-jan","amount":"100.00","basis":"manual_estimate","reason":"` +
				strings.Repeat("x", 501) + `"}`,
			http.StatusUnprocessableEntity, "/reason", "too_long"},
		{"unknown content field", f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath,
			`{"obligation":"ob-jan","amount":"100.00","basis":"manual_estimate",` +
				`"reason":"Estimate","fields":{"box_99_unknown":"1.00"}}`,
			http.StatusUnprocessableEntity, "/fields/box_99_unknown", "unknown_field"},
		{"missing obligation", f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath,
			`{"amount":"100.00","basis":"manual_estimate"}`,
			http.StatusUnprocessableEntity, "/obligation", "required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := f.call(tc.actor, tc.method, tc.target, tc.body)
			decodeF6eProblem(t, rec, tc.status, tc.pointer, tc.reason)
			assertF6eUnchanged(t, f.st, before)
		})
	}
}

func TestF6eDeemedUpdateRevisionUnknownBodyAndMissingRequestRefusals(t *testing.T) {
	t.Parallel()
	f := newF6eFixture(t, f6eDay)
	f.seedEscalatedCurrent()
	f.seedPostedPrior()
	created := f.create("50000.00", filing.DeemedBasisPriorPeriod)
	before := f6eSnapshot(t, f.st)

	missingRevision := f.call(f6eOfficerA(), http.MethodPut,
		"/api/v1/deemed-assessments/"+created.Reference,
		`{"amount":"50000.00","basis":"prior_period"}`)
	decodeF6eProblem(t, missingRevision, http.StatusUnprocessableEntity, "/revision", "required")
	assertF6eUnchanged(t, f.st, before)

	unknownField := f.call(f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath,
		`{"obligation":"ob-jan","amount":"1.00","basis":"manual_estimate","extra":true}`)
	decodeF6eProblem(t, unknownField, http.StatusBadRequest, "", "")
	assertF6eUnchanged(t, f.st, before)

	missing := f.call(f6eOfficerA(), http.MethodPut,
		"/api/v1/deemed-assessments/request-missing",
		`{"revision":1,"amount":"1.00","basis":"prior_period"}`)
	decodeF6eProblem(t, missing, http.StatusNotFound, "", "")
	assertF6eUnchanged(t, f.st, before)

	missingSubmit := f.call(f6eOfficerA(), http.MethodPost,
		"/api/v1/deemed-assessments/request-missing/submission", "")
	decodeF6eProblem(t, missingSubmit, http.StatusNotFound, "", "")
	assertF6eUnchanged(t, f.st, before)

	missingBaseline := f.call(f6eOfficerA(), http.MethodGet,
		"/api/v1/obligations/ob-missing/deemed-baseline", "")
	decodeF6eProblem(t, missingBaseline, http.StatusNotFound, "", "")
	assertF6eUnchanged(t, f.st, before)

	missingCreate := f.call(f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath,
		`{"obligation":"ob-missing","amount":"1000.00","basis":"manual_estimate","reason":"Estimate"}`)
	decodeF6eProblem(t, missingCreate, http.StatusNotFound, "", "")
	assertF6eUnchanged(t, f.st, before)
}

func TestF6eBaselineReportsEligibilityReasonsAndWithoutStandingReturn(t *testing.T) {
	t.Parallel()
	f := newF6eFixture(t, f6eDay)
	f.seedRegistration("typereg-a", "000000001")
	f.seedRegistration("typereg-boot", "000000002")
	f.seedObligation("ob-prior", "vat_monthly", "2026-12-01",
		"2027-01-01", "2027-01-20", "filed")
	f.seedObligation("ob-jan", "vat_monthly", "2027-01-01",
		"2027-02-01", "2027-02-20", filing.ObligationEscalated)
	f.seedObligation("ob-paye", "paye_monthly", "2027-01-01",
		"2027-02-01", "2027-02-20", filing.ObligationEscalated)
	f.seedObligation("ob-future", "vat_monthly", "2027-05-01",
		"2027-05-01", "2027-06-20", filing.ObligationOpen)
	f.seedObligation("ob-boot", "vat_monthly", "2027-04-01",
		"2027-05-01", "2027-05-20", filing.ObligationEscalated)
	f.seedObligation("ob-actual", "vat_monthly", "2027-02-01",
		"2027-03-01", "2027-03-20", filing.ObligationEscalated)
	if _, err := f.st.Exec(f.t.Context(),
		`UPDATE registration_view SET view_state = 'bootstrapping' WHERE registration_reference = $1`,
		"typereg-boot"); err != nil {
		t.Fatalf("mark view bootstrapping: %v", err)
	}
	if _, err := f.st.Exec(f.t.Context(),
		`UPDATE obligation SET registration_reference = 'typereg-boot' WHERE reference = $1`,
		"ob-boot"); err != nil {
		t.Fatalf("move obligation to bootstrapping registration: %v", err)
	}
	f.seedStandingReturn("ob-actual", "return-actual", "submitted")
	if _, err := f.st.Exec(f.t.Context(),
		`INSERT INTO tax_return
		 (reference, obligation, registration_reference, return_type,
		  standing_version, latest_version_no, revision)
		 VALUES ('return-empty', 'ob-prior', 'typereg-a', 'vat_monthly', 0, 0, 1)`); err != nil {
		f.t.Fatalf("insert standing-zero tax return: %v", err)
	}
	before := f6eSnapshot(t, f.st)

	noReturn := decodeF6eBaseline(t, f.call(f6eOfficerA(), http.MethodGet,
		"/api/v1/obligations/ob-jan/deemed-baseline", ""))
	if !noReturn.Eligible || noReturn.NotEligibleReason != "" || noReturn.Content != nil ||
		noReturn.BaselineReturn != "" || noReturn.PriorPeriodStart != "2026-12-01" ||
		noReturn.PriorPeriodEnd != "2027-01-01" {
		t.Fatalf("baseline with prior period and no return = %+v", noReturn)
	}
	ineligible := decodeF6eBaseline(t, f.call(f6eOfficerA(), http.MethodGet,
		"/api/v1/obligations/ob-paye/deemed-baseline", ""))
	if ineligible.Eligible || ineligible.NotEligibleReason != "deemed_not_eligible" {
		t.Fatalf("ineligible baseline = %+v, want deemed_not_eligible", ineligible)
	}
	notOverdue := decodeF6eBaseline(t, f.call(f6eOfficerA(), http.MethodGet,
		"/api/v1/obligations/ob-future/deemed-baseline", ""))
	if notOverdue.Eligible || notOverdue.NotEligibleReason != "deemed_not_eligible" {
		t.Fatalf("not overdue baseline = %+v, want deemed_not_eligible", notOverdue)
	}
	actual := decodeF6eBaseline(t, f.call(f6eOfficerA(), http.MethodGet,
		"/api/v1/obligations/ob-actual/deemed-baseline", ""))
	if actual.Eligible || actual.NotEligibleReason != "actual_return_exists" {
		t.Fatalf("actual return baseline = %+v, want actual_return_exists", actual)
	}
	boot := f.call(f6eOfficerA(), http.MethodGet,
		"/api/v1/obligations/ob-boot/deemed-baseline", "")
	decodeF6eProblem(t, boot, http.StatusConflict, "/registration_reference",
		"registration_view_not_ready")
	bootCreate := f.call(f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath,
		`{"obligation":"ob-boot","amount":"1000.00","basis":"manual_estimate","reason":"Estimate"}`)
	decodeF6eProblem(t, bootCreate, http.StatusConflict, "/registration_reference",
		"registration_view_not_ready")
	assertF6eUnchanged(t, f.st, before)
}

func TestF6eUpdateDraftWithFieldsAndProposedStateRefusal(t *testing.T) {
	t.Parallel()
	f := newF6eFixture(t, f6eDay)
	f.seedEscalatedCurrent()
	body := `{"obligation":"ob-jan","amount":"10000.00","basis":"manual_estimate",` +
		`"reason":"Estimate","fields":{"box_01_std_sales":"100000.00",` +
		`"box_03_input_vat":"0.00","box_04_import_vat":"0.00"}}`
	created := decodeF6eView(t, f.call(f6eOfficerA(), http.MethodPost,
		filing.DeemedAssessmentsPath, body), http.StatusCreated)
	if created.Computed["box_02_output_vat"] != "10000.00" ||
		created.Computed["box_05_net_tax_due"] != "10000.00" ||
		string(created.Content.Fields["box_01_std_sales"]) != `"100000.00"` {
		t.Fatalf("explicit fields valuation = content %+v computed %+v",
			created.Content.Fields, created.Computed)
	}
	submitted := decodeF6eView(t, f.call(f6eOfficerA(), http.MethodPost,
		"/api/v1/deemed-assessments/"+created.Reference+"/submission", ""),
		http.StatusOK)
	if submitted.State != filing.RequestStateProposed {
		t.Fatalf("submitted state = %q, want proposed", submitted.State)
	}
	before := f6eSnapshot(t, f.st)
	notDraft := f.call(f6eOfficerA(), http.MethodPut,
		"/api/v1/deemed-assessments/"+created.Reference,
		`{"revision":2,"amount":"10000.00","basis":"manual_estimate","reason":"Estimate"}`)
	decodeF6eProblem(t, notDraft, http.StatusConflict, "/request", "invalid_state")
	assertF6eUnchanged(t, f.st, before)
}

func TestF6eSubmissionDetectsActualReturnAfterDraft(t *testing.T) {
	t.Parallel()
	f := newF6eFixture(t, f6eDay)
	f.seedEscalatedCurrent()
	created := decodeF6eView(t, f.call(f6eOfficerA(), http.MethodPost,
		filing.DeemedAssessmentsPath,
		`{"obligation":"ob-jan","amount":"10000.00","basis":"manual_estimate","reason":"Estimate"}`),
		http.StatusCreated)
	f.seedStandingReturn("ob-jan", "return-jan", "submitted")
	before := f6eSnapshot(t, f.st)
	updateRefused := f.call(f6eOfficerA(), http.MethodPut,
		"/api/v1/deemed-assessments/"+created.Reference,
		`{"revision":1,"amount":"10000.00","basis":"manual_estimate","reason":"Estimate"}`)
	decodeF6eProblem(t, updateRefused, http.StatusConflict, "/obligation", "actual_return_exists")
	assertF6eUnchanged(t, f.st, before)
	refused := f.call(f6eOfficerA(), http.MethodPost,
		"/api/v1/deemed-assessments/"+created.Reference+"/submission", "")
	decodeF6eProblem(t, refused, http.StatusConflict, "/obligation", "actual_return_exists")
	assertF6eUnchanged(t, f.st, before)
}

func TestF6eHandlerMethodsAndNotFound(t *testing.T) {
	t.Parallel()
	f := newF6eFixture(t, f6eDay)
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, filing.DeemedAssessmentsPath, http.StatusMethodNotAllowed},
		{http.MethodDelete, "/api/v1/obligations/ob-x/deemed-baseline", http.StatusMethodNotAllowed},
		{http.MethodPost, "/api/v1/deemed-assessments/request-x", http.StatusMethodNotAllowed},
		{http.MethodGet, "/api/v1/deemed-assessments/request-x/submission", http.StatusMethodNotAllowed},
		{http.MethodGet, "/api/v1/unknown/deemed", http.StatusNotFound},
	} {
		rec := f.call(f6eOfficerA(), tc.method, tc.path, "")
		if rec.Code != tc.want {
			t.Fatalf("%s %s = %d, want %d; body=%s",
				tc.method, tc.path, rec.Code, tc.want, rec.Body.String())
		}
	}
	badCreate := f.call(f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath, "{")
	decodeF6eProblem(t, badCreate, http.StatusBadRequest, "", "")
	badUpdate := f.call(f6eOfficerA(), http.MethodPut,
		filing.DeemedAssessmentsPath+"/request-x", "{")
	decodeF6eProblem(t, badUpdate, http.StatusBadRequest, "", "")
	badSubmit := f.call(f6eOfficerA(), http.MethodPost,
		filing.DeemedAssessmentsPath+"/request-x/submission", "{")
	decodeF6eProblem(t, badSubmit, http.StatusBadRequest, "", "")
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/v1/obligations/ob-x/deemed-baseline", ""},
		{http.MethodPost, filing.DeemedAssessmentsPath, `{}`},
		{http.MethodPut, filing.DeemedAssessmentsPath + "/request-x", `{}`},
		{http.MethodPost, filing.DeemedAssessmentsPath + "/request-x/submission", ""},
	} {
		req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path,
			strings.NewReader(tc.body))
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		decodeF6eProblem(t, rec, http.StatusUnauthorized, "", "")
	}
}

func assertF6eRequestRow(t *testing.T, st *store.Store, ref, state string, revision int) {
	t.Helper()
	var gotState string
	var gotRevision int
	if err := st.QueryRow(t.Context(),
		`SELECT state, revision FROM request WHERE reference = $1`, ref).
		Scan(&gotState, &gotRevision); err != nil {
		t.Fatalf("read request %s: %v", ref, err)
	}
	if gotState != state || gotRevision != revision {
		t.Fatalf("request %s = state %q rev %d, want %q rev %d",
			ref, gotState, gotRevision, state, revision)
	}
}

func assertF6eHistoryCount(t *testing.T, st *store.Store, ref string, want int) {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM request_history WHERE request = $1`, ref).Scan(&count); err != nil {
		t.Fatalf("count request history %s: %v", ref, err)
	}
	if count != want {
		t.Fatalf("request history %s = %d, want %d", ref, count, want)
	}
}

func assertF6eHistory(t *testing.T, st *store.Store, ref string, sequence int,
	from, to, cause string,
) {
	t.Helper()
	var gotFrom, gotTo, gotCause, actor string
	var recordedAt time.Time
	if err := st.QueryRow(t.Context(),
		`SELECT from_state, to_state, cause, actor, recorded_at
		 FROM request_history WHERE request = $1 AND sequence = $2`, ref, sequence).
		Scan(&gotFrom, &gotTo, &gotCause, &actor, &recordedAt); err != nil {
		t.Fatalf("read request history %s/%d: %v", ref, sequence, err)
	}
	if gotFrom != from || gotTo != to || gotCause != cause ||
		actor != "principal-enforcement-a" || !recordedAt.Equal(f6eDay) {
		t.Fatalf("history %s/%d = %s->%s %s by %s at %s, want %s->%s %s",
			ref, sequence, gotFrom, gotTo, gotCause, actor, recordedAt, from, to, cause)
	}
}

func assertF6eDeemedRow(t *testing.T, st *store.Store, requestRef,
	basis, baselineReturn string, baselineVersion int, amount string,
) {
	t.Helper()
	var gotBasis, gotBaseline, content string
	var gotVersion, resulting int
	if err := st.QueryRow(t.Context(),
		`SELECT basis, baseline_return, baseline_version, content::text, resulting_version
		 FROM deemed_assessment WHERE request = $1`, requestRef).
		Scan(&gotBasis, &gotBaseline, &gotVersion, &content, &resulting); err != nil {
		t.Fatalf("read deemed assessment %s: %v", requestRef, err)
	}
	if gotBasis != basis || gotBaseline != baselineReturn ||
		gotVersion != baselineVersion || resulting != 0 {
		t.Fatalf("deemed row = basis %q baseline %q/%d resulting %d, want %q %q/%d 0",
			gotBasis, gotBaseline, gotVersion, resulting, basis, baselineReturn, baselineVersion)
	}
	var decoded filing.ReturnVersionContent
	if err := json.Unmarshal([]byte(content), &decoded); err != nil {
		t.Fatalf("decode deemed content: %v; content=%s", err, content)
	}
	if string(decoded.Fields["box_05_net_tax_due"]) != `"`+amount+`"` {
		t.Fatalf("deemed content tax due = %s, want %s; all=%+v",
			decoded.Fields["box_05_net_tax_due"], amount, decoded.Fields)
	}
}

func assertF6ePinnedSchedule(t *testing.T, st *store.Store, ref string) {
	t.Helper()
	var schedule string
	if err := st.QueryRow(t.Context(),
		`SELECT schedule::text FROM request WHERE reference = $1`, ref).Scan(&schedule); err != nil {
		t.Fatalf("read pinned schedule %s: %v", ref, err)
	}
	var pinned struct {
		Chain []struct {
			Role    string `json:"role"`
			Minimum int    `json:"minimum"`
		} `json:"chain"`
	}
	if err := json.Unmarshal([]byte(schedule), &pinned); err != nil {
		t.Fatalf("decode pinned schedule: %v; schedule=%s", err, schedule)
	}
	if len(pinned.Chain) != 1 || pinned.Chain[0].Role != "enforcement_manager" ||
		pinned.Chain[0].Minimum != 1 {
		t.Fatalf("pinned schedule = %+v, want one enforcement_manager level", pinned)
	}
}

func assertF6eObligationUnchanged(t *testing.T, st *store.Store, ref, state string,
	revision int,
) {
	t.Helper()
	var gotState string
	var gotRevision int
	if err := st.QueryRow(t.Context(),
		`SELECT state, revision FROM obligation WHERE reference = $1`, ref).
		Scan(&gotState, &gotRevision); err != nil {
		t.Fatalf("read obligation %s: %v", ref, err)
	}
	if gotState != state || gotRevision != revision {
		t.Fatalf("obligation %s = %q rev %d, want %q rev %d",
			ref, gotState, gotRevision, state, revision)
	}
}
