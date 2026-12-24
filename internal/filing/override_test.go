package filing_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

func f2hCommissionerA() auth.Principal {
	return auth.Principal{
		ID: "principal-commissioner-a", Roles: []auth.Role{auth.RoleCommissioner},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
}

func f2hSeedAtLimit(t *testing.T, f *f2gFixture) {
	t.Helper()
	f.seedObligation(f2fOpenObligation())
	f2fSeedRequest(t, f.st, "request-extension-approved", "extension", "approved")
	if _, err := f.st.Exec(t.Context(),
		`UPDATE obligation SET effective_due_date = '2027-02-19',
		   extended_due_date = '2027-02-19' WHERE reference = 'ob-dec'`); err != nil {
		t.Fatalf("mark obligation extended: %v", err)
	}
	if _, err := f.st.Exec(t.Context(),
		`INSERT INTO obligation_extension
		 (request, obligation, previous_due_date, new_due_date)
		 VALUES ('request-extension-approved', 'ob-dec', '2027-01-20', '2027-02-19')`); err != nil {
		t.Fatalf("seed prior extension row: %v", err)
	}
}

func f2hProposeOverride(t *testing.T, f *f2gFixture,
	actor auth.Principal, reason string,
) filing.RequestView {
	t.Helper()
	rec := f2fCall(t, f.handler, actor, http.MethodPost,
		"/api/v1/obligations/ob-dec/extension-requests",
		`{"reason":`+mustJSONString(t, reason)+`}`)
	return decodeF2fView(t, rec, http.StatusCreated)
}

func mustJSONString(t *testing.T, value string) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode JSON string: %v", err)
	}
	return string(raw)
}

func TestF2hOverrideMovesDueDateOnlyAfterSeniorChainApproves(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f2hSeedAtLimit(t, f)
	const note = "Internal note: statutory disaster relief"
	created := f2hProposeOverride(t, f, f2gMakerA(), "  "+note+"  ")
	if !strings.HasPrefix(created.Reference, "request-") ||
		created.Kind != "extension_override" || created.State != "proposed" ||
		created.Reason != note || created.ReasonCategory != "statutory_override" ||
		created.CurrentDueDate != "2027-02-19" ||
		created.ProposedDueDate != "2027-03-22" || created.ProposedBy != "principal-maker-a" {
		t.Fatalf("proposed override = %+v", created)
	}
	assertF2hObligationDue(t, f, "2027-02-19")
	if got := f2gRowCount(t, f,
		`SELECT count(*) FROM obligation_extension WHERE request = $1`,
		created.Reference); got != 0 {
		t.Fatalf("extension rows before approval = %d, want 0", got)
	}

	before := f2gSnapshot(t, f.st)
	checker := f.decide(f1eCheckerA(), created.Reference, `{"decision":"approve"}`)
	decodeF2fProblem(t, checker, http.StatusForbidden, "/roles",
		string(domain.ReasonRoleMissing))
	f2gAssertUnchanged(t, f.st, before)

	first := decodeF2fView(t, f.decide(f2gSupervisorA(), created.Reference,
		`{"decision":"approve"}`), http.StatusOK)
	if first.State != "proposed" || first.Revision != 2 || len(first.History) != 2 {
		t.Fatalf("supervisor vote = %+v, want still proposed after level one", first)
	}
	assertF2fHistoryRow(t, first.History[1], 2, "proposed", "proposed", "voted",
		"principal-supervisor-a")
	if got := f2gRowCount(t, f, `SELECT count(*) FROM obligation_extension
		WHERE request = $1`, created.Reference); got != 0 {
		t.Fatalf("extension rows after first senior vote = %d, want 0", got)
	}

	final := decodeF2fView(t, f.decide(f2hCommissionerA(), created.Reference,
		`{"decision":"approve"}`), http.StatusOK)
	if final.State != "approved" || final.Revision != 3 || len(final.History) != 3 {
		t.Fatalf("approved override = %+v", final)
	}
	assertF2hExtensionRow(t, f, created.Reference)
	assertF2hObligationList(t, f, note)
	if got := f2gRowCount(t, f,
		`SELECT count(*) FROM request_vote WHERE request = $1`, created.Reference); got != 2 {
		t.Fatalf("override votes = %d, want 2", got)
	}
	assertF2hApprovalEvents(t, f)
}

func assertF2hExtensionRow(t *testing.T, f *f2gFixture, requestRef string) {
	t.Helper()
	var obligation, previous, next, category string
	var override bool
	if err := f.st.QueryRow(t.Context(),
		`SELECT obligation, previous_due_date, new_due_date, override, reason_category
		 FROM obligation_extension WHERE request = $1`, requestRef).
		Scan(&obligation, &previous, &next, &override, &category); err != nil {
		t.Fatalf("read override extension row: %v", err)
	}
	if obligation != "ob-dec" || previous != "2027-02-19" || next != "2027-03-22" ||
		!override || category != filing.ExtensionReasonCategoryOverride {
		t.Fatalf("override extension row = %s %s->%s override %v category %q",
			obligation, previous, next, override, category)
	}
}

func assertF2hObligationList(t *testing.T, f *f2gFixture, note string) {
	t.Helper()
	handler := filing.NewObligationHandler(f.st, f.pack, f.clock)
	rec := obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/taxpayers/000000001/obligations")
	page := decodeObligationPage(t, rec, http.StatusOK)
	if len(page.Obligations) != 1 {
		t.Fatalf("owner obligation list = %+v, want one row", page.Obligations)
	}
	view := page.Obligations[0]
	if view.EffectiveDueDate != "2027-03-22" || view.ExtendedDueDate != "2027-03-22" ||
		view.ExtensionsUsed != 2 || !view.ExtensionOverride ||
		view.ExtensionReasonCategory != filing.ExtensionReasonCategoryOverride {
		t.Fatalf("listed overridden obligation = %+v", view)
	}
	if strings.Contains(rec.Body.String(), note) {
		t.Fatalf("owner obligation list leaked internal note %q: %s", note, rec.Body.String())
	}
}

func assertF2hObligationDue(t *testing.T, f *f2gFixture, due string) {
	t.Helper()
	var effective, state string
	if err := f.st.QueryRow(t.Context(),
		`SELECT effective_due_date, state FROM obligation WHERE reference = 'ob-dec'`).
		Scan(&effective, &state); err != nil {
		t.Fatalf("read obligation: %v", err)
	}
	if effective != due || state != "open" {
		t.Fatalf("obligation = due %s state %s, want open due %s", effective, state, due)
	}
}

func assertF2hApprovalEvents(t *testing.T, f *f2gFixture) {
	t.Helper()
	if got := countF2gEvents(t, f, filing.ActionObligationDueDateChanged); got != 1 {
		t.Fatalf("override due date events = %d, want 1", got)
	}
	if got := countF2gEvents(t, f, filing.ActionFilingExtensionDecision); got != 1 {
		t.Fatalf("override decision events = %d, want 1", got)
	}
	var effective string
	if err := f.st.QueryRow(t.Context(),
		`SELECT effective_due_date FROM obligation WHERE reference = 'ob-dec'`).
		Scan(&effective); err != nil {
		t.Fatalf("read obligation due date: %v", err)
	}
	if effective != "2027-03-22" {
		t.Fatalf("obligation effective due date = %s, want 2027-03-22", effective)
	}
}

func TestF2hOfficerProposalValidationScopeAndSeparation(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f2hSeedAtLimit(t, f)
	path := "/api/v1/obligations/ob-dec/extension-requests"

	before := f2gSnapshot(t, f.st)
	for _, tc := range []struct {
		name   string
		actor  auth.Principal
		body   string
		status int
		ptr    string
		reason string
	}{
		{"missing reason", f2gMakerA(), `{}`, http.StatusUnprocessableEntity,
			"/reason", "reason_required"},
		{"long reason", f2gMakerA(), `{"reason":"` + strings.Repeat("x", 501) + `"}`,
			http.StatusUnprocessableEntity, "/reason", "too_long"},
		{"malformed body", f2gMakerA(), `{`, http.StatusBadRequest, "", ""},
		{"legal officer", auth.Principal{ID: "principal-legal", Roles: []auth.Role{auth.RoleLegalOfficer},
			Office: "A", Offices: []auth.Office{"A"}}, `{"reason":"Override"}`,
			http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"checker other office", f2gCheckerB(), `{"reason":"Override"}`,
			http.StatusForbidden, "/office", string(domain.ReasonOfficeScope)},
		{"unknown obligation", f2gMakerA(), `{"reason":"Override"}`,
			http.StatusNotFound, "", ""},
	} {
		target := path
		if tc.name == "unknown obligation" {
			target = "/api/v1/obligations/ob-missing/extension-requests"
		}
		rec := f2fCall(t, f.handler, tc.actor, http.MethodPost, target, tc.body)
		decodeF2fProblem(t, rec, tc.status, tc.ptr, tc.reason)
		f2gAssertUnchanged(t, f.st, before)
	}

	if _, err := f.st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		"typereg-a", filing.ViewStale); err != nil {
		t.Fatalf("mark view stale: %v", err)
	}
	before = f2gSnapshot(t, f.st)
	decodeF2fProblem(t, f2fCall(t, f.handler, f2gMakerA(), http.MethodPost, path,
		`{"reason":"Override"}`), http.StatusConflict, "/registration_reference",
		string(domain.ReasonRegistrationViewNotReady))
	f2gAssertUnchanged(t, f.st, before)
	if _, err := f.st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		"typereg-a", filing.ViewReady); err != nil {
		t.Fatalf("mark view ready: %v", err)
	}

	created := f2hProposeOverride(t, f, f2gSupervisorA(), "Senior reason")
	before = f2gSnapshot(t, f.st)
	second := f2fCall(t, f.handler, f2gMakerA(), http.MethodPost, path,
		`{"reason":"Another override"}`)
	decodeF2fProblem(t, second, http.StatusConflict, "/obligation",
		string(domain.ReasonExtensionAlreadyPending))
	f2gAssertUnchanged(t, f.st, before)

	own := f.decide(f2gSupervisorA(), created.Reference, `{"decision":"approve"}`)
	decodeF2fProblem(t, own, http.StatusForbidden, "/decider",
		string(domain.ReasonSeparationOfDuties))
	f2gAssertUnchanged(t, f.st, before)

	if _, err := f.st.Exec(t.Context(),
		`UPDATE obligation SET state = 'filed', filed_return = 'return-1',
		   revision = revision + 1 WHERE reference = 'ob-dec'`); err != nil {
		t.Fatalf("mark obligation filed: %v", err)
	}
	before = f2gSnapshot(t, f.st)
	filed := f2fCall(t, f.handler, f2gMakerA(), http.MethodPost, path,
		`{"reason":"After approval"}`)
	decodeF2fProblem(t, filed, http.StatusConflict, "/obligation",
		string(domain.ReasonObligationAlreadyFiled))
	f2gAssertUnchanged(t, f.st, before)
}

func TestF2hDirectOverrideServiceCreatesOverride(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f2hSeedAtLimit(t, f)
	svc := filing.NewRequestService(f.st, f.pack, f.clock)
	in := filing.ExtensionRequestInput{Reason: "Direct officer override"}
	if _, err := svc.CreateExtensionOverrideRequest(t.Context(), auth.Principal{}, "ob-dec", in); err == nil {
		t.Fatal("override without an officer role accepted")
	}
	view, err := svc.CreateExtensionOverrideRequest(t.Context(), f2gMakerA(), "ob-dec", in)
	if err != nil {
		t.Fatalf("direct override: %v", err)
	}
	if view.Kind != "extension_override" || view.State != "proposed" ||
		view.ProposedBy != "principal-maker-a" || view.Reason != in.Reason {
		t.Fatalf("direct override = %+v", view)
	}
}

func TestF2hOverrideRowsDefaultAndNormalExtensionCategory(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f.seedObligation(f2fOpenObligation())
	proposal := f.propose()
	decodeF2fView(t, f.decide(f1eCheckerA(), proposal.Reference, `{"decision":"approve"}`),
		http.StatusOK)
	var override bool
	var category string
	if err := f.st.QueryRow(t.Context(),
		`SELECT override, reason_category FROM obligation_extension WHERE request = $1`,
		proposal.Reference).Scan(&override, &category); err != nil {
		t.Fatalf("read normal extension row: %v", err)
	}
	if override || category != filing.ExtensionReasonCategoryExtension {
		t.Fatalf("normal extension row = override %v category %q", override, category)
	}
	handler := filing.NewObligationHandler(f.st, f.pack, f.clock)
	rec := obligationRead(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/obligations/ob-dec")
	view := decodeObligationView(t, rec)
	if view.ExtensionOverride || view.ExtensionReasonCategory != filing.ExtensionReasonCategoryExtension ||
		view.EffectiveDueDate != "2027-02-19" {
		t.Fatalf("read extended obligation = %+v", view)
	}
}
