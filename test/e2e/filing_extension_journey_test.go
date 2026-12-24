package e2e

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

// TestFilingJ08ExtensionRequestThroughHTTP walks the request and withdrawal
// part of J8 on the production build: the owner proposes a pack-length
// extension without moving the obligation, a second request conflicts with an
// unchanged snapshot, and the shared request path reads and withdraws it.
func TestFilingJ08ExtensionRequestThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingj08").url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)
	c := newFilingClock(t, a)
	c.toDay("2027-01-05")

	registrationPath := "/api/v1/registrations/" + vat.Reference + "/obligations"
	listed := journeyCall(t, a, "owner lists obligations", http.MethodGet,
		registrationPath, testTokenApplicant1, "")
	journeyStatus(t, "owner lists obligations", listed, http.StatusOK)
	var page filing.ObligationPage
	journeyDecode(t, "owner lists obligations", listed, &page)
	obligation := filingJ08DecemberObligation(t, page, testInstant.Format(time.DateOnly))

	path := "/api/v1/obligations/" + obligation.Reference + "/extension-requests"
	before := filingSnapshot(t, a)
	missing := journeyCall(t, a, "extension request without reason", http.MethodPost,
		path, testTokenApplicant1, "{}")
	journeyAssertIssue(t, "extension request without reason", missing,
		"/reason", "reason_required", "")
	if got := filingSnapshot(t, a); got != before {
		t.Fatalf("refused extension request changed snapshot: before=%+v after=%+v", before, got)
	}

	created := journeyCall(t, a, "owner requests extension", http.MethodPost,
		path, testTokenApplicant1, `{"reason":"Additional time to gather invoices"}`)
	view := journeyDecodeResponse[filing.RequestView](t, "owner requests extension", created, http.StatusCreated)
	if view.State != "proposed" || view.RequestedDays != 30 ||
		view.CurrentDueDate != "2027-01-20" || view.ProposedDueDate != "2027-02-19" ||
		len(view.History) != 1 || view.History[0].ToState != "proposed" {
		t.Fatalf("created extension request = %+v", view)
	}
	assertFilingJ08DueDate(t, a, obligation.Reference, "2027-01-20", "open")

	before = filingSnapshot(t, a)
	second := journeyCall(t, a, "second extension request while pending", http.MethodPost,
		path, testTokenApplicant1, `{"reason":"Another request"}`)
	journeyConflict(t, "second extension request while pending", second,
		"/obligation", "extension_already_pending")
	if got := filingSnapshot(t, a); got != before {
		t.Fatalf("pending conflict changed snapshot: before=%+v after=%+v", before, got)
	}

	requestPath := "/api/v1/filing-requests/" + view.Reference
	read := journeyCall(t, a, "owner reads request", http.MethodGet,
		requestPath, testTokenApplicant1, "")
	readView := journeyDecodeResponse[filing.RequestView](t, "owner reads request", read, http.StatusOK)
	if readView.Reference != view.Reference || readView.State != "proposed" || len(readView.History) != 1 {
		t.Fatalf("read request = %+v", readView)
	}
	other := journeyCall(t, a, "another applicant reads request", http.MethodGet,
		requestPath, testTokenApplicant2, "")
	journeyProblem(t, "another applicant reads request", other, http.StatusNotFound)
	if got := filingSnapshot(t, a); got != before {
		t.Fatalf("refused request read changed snapshot: before=%+v after=%+v", before, got)
	}

	withdrawn := journeyCall(t, a, "owner withdraws request", http.MethodPost,
		requestPath+"/withdrawal", testTokenApplicant1, "")
	withdrawnView := journeyDecodeResponse[filing.RequestView](t, "owner withdraws request", withdrawn, http.StatusOK)
	if withdrawnView.State != "withdrawn" || withdrawnView.Revision != 2 ||
		len(withdrawnView.History) != 2 || withdrawnView.History[1].ToState != "withdrawn" {
		t.Fatalf("withdrawn request = %+v", withdrawnView)
	}
	assertFilingJ08DueDate(t, a, obligation.Reference, "2027-01-20", "open")
	if got := readJSONCount(t, a.filingStore, `SELECT count(*) FROM filing.request`); got != 1 {
		t.Fatalf("stored requests = %d, want 1", got)
	}
	if got := readJSONCount(t, a.filingStore, `SELECT count(*) FROM filing.request_history`); got != 2 {
		t.Fatalf("stored request history = %d, want 2", got)
	}
}

func filingJ08DecemberObligation(t *testing.T, page filing.ObligationPage,
	periodStart string,
) filing.ObligationView {
	t.Helper()
	for _, item := range page.Obligations {
		if item.PeriodStart == periodStart {
			return item
		}
	}
	t.Fatalf("obligation page has no period starting %s: %+v", periodStart, page.Obligations)
	return filing.ObligationView{}
}

func assertFilingJ08DueDate(t *testing.T, a *app, obligation, due, state string) {
	t.Helper()
	read := journeyCall(t, a, "owner reads obligation", http.MethodGet,
		"/api/v1/obligations/"+obligation, testTokenApplicant1, "")
	view := journeyDecodeResponse[filing.ObligationView](t, "owner reads obligation", read, http.StatusOK)
	if view.EffectiveDueDate != due || view.State != state || view.Extended {
		t.Fatalf("obligation = due %s state %s extended %v, want %s %s unextended",
			view.EffectiveDueDate, view.State, view.Extended, due, state)
	}
}

// TestFilingJ08ExtensionDecisionThroughHTTP walks the decision half of J8 on
// the production build: a taxpayer cannot decide, a separate checker approves
// and the due date moves while the statutory date stands, a second decision
// conflicts, the overdue stage stays quiet, and both decision events are
// published once.
func TestFilingJ08ExtensionDecisionThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingj08decision").url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)
	c := newFilingClock(t, a)
	c.toDay("2027-01-05")

	page := filingJ08Obligations(t, a, vat.Reference)
	obligation := filingJ08DecemberObligation(t, page, testInstant.Format(time.DateOnly))
	requests := "/api/v1/obligations/" + obligation.Reference + "/extension-requests"
	created := journeyCall(t, a, "owner requests extension", http.MethodPost,
		requests, testTokenApplicant1, `{"reason":"Additional time to gather invoices"}`)
	view := journeyDecodeResponse[filing.RequestView](t, "owner requests extension",
		created, http.StatusCreated)
	if view.State != "proposed" || view.ProposedDueDate != "2027-02-19" {
		t.Fatalf("extension request = %+v", view)
	}
	decisionPath := "/api/v1/filing-requests/" + view.Reference + "/decision"

	before := filingSnapshot(t, a)
	taxpayer := journeyCall(t, a, "taxpayer tries to decide", http.MethodPost,
		decisionPath, testTokenApplicant1, `{"decision":"approve"}`)
	problem := journeyProblemResponse(t, "taxpayer tries to decide", taxpayer, http.StatusForbidden)
	if len(problem.Errors) == 0 || problem.Errors[0].Reason != "role_missing" {
		t.Fatalf("taxpayer decision problem = %+v, want role_missing", problem.Errors)
	}
	if got := filingSnapshot(t, a); got != before {
		t.Fatalf("refused taxpayer decision changed snapshot: before=%+v after=%+v", before, got)
	}

	approved := journeyCall(t, a, "checker approves extension", http.MethodPost,
		decisionPath, testTokenCheckerA, `{"decision":"approve"}`)
	decided := journeyDecodeResponse[filing.RequestView](t, "checker approves extension",
		approved, http.StatusOK)
	if decided.State != "approved" || decided.Revision != 2 || len(decided.History) != 2 {
		t.Fatalf("approved request = %+v", decided)
	}
	assertFilingJ08ExtendedObligation(t, a, obligation.Reference)
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionObligationDueDateChanged)); got != 1 {
		t.Fatalf("due date events = %d, want 1", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionFilingExtensionDecision)); got != 1 {
		t.Fatalf("extension decision events = %d, want 1", got)
	}

	before = filingSnapshot(t, a)
	again := journeyCall(t, a, "second checker decides approved request", http.MethodPost,
		decisionPath, testTokenCheckerA2, `{"decision":"approve"}`)
	journeyConflict(t, "second checker decides approved request", again,
		"/request", "invalid_state")
	if got := filingSnapshot(t, a); got != before {
		t.Fatalf("refused second decision changed snapshot: before=%+v after=%+v", before, got)
	}

	c.toDay("2027-01-21")
	assertFilingJ08ExtendedObligation(t, a, obligation.Reference)
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionObligationOverdue)); got != 0 {
		t.Fatalf("overdue events after extension = %d, want 0", got)
	}
}

func filingJ08Obligations(t *testing.T, a *app, registration string) filing.ObligationPage {
	t.Helper()
	listed := journeyCall(t, a, "owner lists obligations", http.MethodGet,
		"/api/v1/registrations/"+registration+"/obligations", testTokenApplicant1, "")
	journeyStatus(t, "owner lists obligations", listed, http.StatusOK)
	var page filing.ObligationPage
	journeyDecode(t, "owner lists obligations", listed, &page)
	return page
}

func assertFilingJ08ExtendedObligation(t *testing.T, a *app, obligation string) {
	t.Helper()
	read := journeyCall(t, a, "owner reads extended obligation", http.MethodGet,
		"/api/v1/obligations/"+obligation, testTokenApplicant1, "")
	view := journeyDecodeResponse[filing.ObligationView](t, "owner reads extended obligation",
		read, http.StatusOK)
	if view.EffectiveDueDate != "2027-02-19" || view.ExtendedDueDate != "2027-02-19" ||
		view.StatutoryDueDate != "2027-01-20" || !view.Extended || view.ExtensionsUsed != 1 ||
		view.State != filing.ObligationOpen {
		t.Fatalf("extended obligation = %+v", view)
	}
}

// TestFilingJ23ExtensionLimitOverrideThroughHTTP proves the FIL-004 override
// clause on the production build: a taxpayer is refused beyond the limit, an
// officer proposes a reasoned override, a checker without the senior role is
// refused, supervisor then commissioner approvals move the due date and mark
// the extension row as an override, the taxpayer list shows the reason
// category without the internal note, and the proposer cannot approve.
func TestFilingJ23ExtensionLimitOverrideThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingj23").url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)
	c := newFilingClock(t, a)
	c.toDay("2027-01-05")

	page := filingJ08Obligations(t, a, vat.Reference)
	obligation := filingJ08DecemberObligation(t, page, testInstant.Format(time.DateOnly))
	requests := "/api/v1/obligations/" + obligation.Reference + "/extension-requests"
	created := journeyCall(t, a, "owner requests extension", http.MethodPost,
		requests, testTokenApplicant1, `{"reason":"Additional time to gather invoices"}`)
	first := journeyDecodeResponse[filing.RequestView](t, "owner requests extension",
		created, http.StatusCreated)
	approved := journeyCall(t, a, "checker approves extension", http.MethodPost,
		"/api/v1/filing-requests/"+first.Reference+"/decision",
		testTokenCheckerA, `{"decision":"approve"}`)
	journeyStatus(t, "checker approves extension", approved, http.StatusOK)
	assertFilingJ08ExtendedObligation(t, a, obligation.Reference)

	before := filingSnapshot(t, a)
	second := journeyCall(t, a, "taxpayer requests beyond the extension limit", http.MethodPost,
		requests, testTokenApplicant1, `{"reason":"Another extension"}`)
	journeyConflict(t, "taxpayer requests beyond the extension limit", second,
		"/obligation", "extension_limit_reached")
	if got := filingSnapshot(t, a); got != before {
		t.Fatalf("refused taxpayer request changed snapshot: before=%+v after=%+v", before, got)
	}

	const note = "Internal note: statutory disaster relief case 42"
	proposed := journeyCall(t, a, "officer proposes extension override", http.MethodPost,
		requests, testTokenMakerA, journeyBody(t, "officer proposes extension override",
			map[string]any{"reason": note}))
	override := journeyDecodeResponse[filing.RequestView](t,
		"officer proposes extension override", proposed, http.StatusCreated)
	if override.Kind != "extension_override" || override.State != "proposed" ||
		override.Reason != note || override.ReasonCategory != "statutory_override" ||
		override.CurrentDueDate != "2027-02-19" || override.ProposedDueDate != "2027-03-22" {
		t.Fatalf("proposed override = %+v", override)
	}
	assertFilingJ23Obligation(t, a, obligation.Reference, "2027-02-19", 1, false, "extension")
	decisionPath := "/api/v1/filing-requests/" + override.Reference + "/decision"

	before = filingSnapshot(t, a)
	checker := journeyCall(t, a, "checker without senior role votes", http.MethodPost,
		decisionPath, testTokenCheckerA, `{"decision":"approve"}`)
	problem := journeyProblemResponse(t, "checker without senior role votes",
		checker, http.StatusForbidden)
	if len(problem.Errors) == 0 || problem.Errors[0].Reason != "role_missing" {
		t.Fatalf("checker vote problem = %+v, want role_missing", problem.Errors)
	}
	if got := filingSnapshot(t, a); got != before {
		t.Fatalf("refused checker vote changed snapshot: before=%+v after=%+v", before, got)
	}

	supervisor := journeyCall(t, a, "supervisor approves override", http.MethodPost,
		decisionPath, "supervisor-a", `{"decision":"approve"}`)
	partial := journeyDecodeResponse[filing.RequestView](t,
		"supervisor approves override", supervisor, http.StatusOK)
	if partial.State != "proposed" || partial.Revision != 2 {
		t.Fatalf("supervisor vote = %+v, want proposed at revision 2", partial)
	}
	assertFilingJ23Obligation(t, a, obligation.Reference, "2027-02-19", 1, false, "extension")

	commissioner := journeyCall(t, a, "commissioner approves override", http.MethodPost,
		decisionPath, "commissioner-a", `{"decision":"approve"}`)
	approvedOverride := journeyDecodeResponse[filing.RequestView](t,
		"commissioner approves override", commissioner, http.StatusOK)
	if approvedOverride.State != "approved" || approvedOverride.Revision != 3 {
		t.Fatalf("approved override = %+v, want approved at revision 3", approvedOverride)
	}
	listed := journeyCall(t, a, "owner lists overridden obligations", http.MethodGet,
		"/api/v1/taxpayers/"+fx.TIN+"/obligations", testTokenApplicant1, "")
	assertFilingJ23ListedOverride(t, listed, obligation.Reference, note)
	assertFilingJ23StoredOverride(t, a, override.Reference)
	assertFilingJ23Events(t, a)

	secondProposal := journeyCall(t, a, "supervisor proposes another override", http.MethodPost,
		requests, "supervisor-a", `{"reason":"Second override"}`)
	again := journeyDecodeResponse[filing.RequestView](t,
		"supervisor proposes another override", secondProposal, http.StatusCreated)
	before = filingSnapshot(t, a)
	ownVote := journeyCall(t, a, "proposer tries to approve own override", http.MethodPost,
		"/api/v1/filing-requests/"+again.Reference+"/decision", "supervisor-a",
		`{"decision":"approve"}`)
	ownProblem := journeyProblemResponse(t, "proposer tries to approve own override",
		ownVote, http.StatusForbidden)
	if len(ownProblem.Errors) == 0 || ownProblem.Errors[0].Reason != "separation_of_duties" {
		t.Fatalf("proposer vote problem = %+v, want separation_of_duties", ownProblem.Errors)
	}
	if got := filingSnapshot(t, a); got != before {
		t.Fatalf("refused proposer vote changed snapshot: before=%+v after=%+v", before, got)
	}
}

func assertFilingJ23Obligation(t *testing.T, a *app, obligation, due string,
	used int, override bool, category string,
) {
	t.Helper()
	read := journeyCall(t, a, "owner reads obligation", http.MethodGet,
		"/api/v1/obligations/"+obligation, testTokenApplicant1, "")
	view := journeyDecodeResponse[filing.ObligationView](t, "owner reads obligation",
		read, http.StatusOK)
	if view.EffectiveDueDate != due || view.ExtendedDueDate != due ||
		view.StatutoryDueDate != "2027-01-20" || !view.Extended ||
		view.ExtensionsUsed != used || view.ExtensionOverride != override ||
		view.ExtensionReasonCategory != category || view.State != filing.ObligationOpen {
		t.Fatalf("obligation = %+v, want due %s used %d override %v category %q",
			view, due, used, override, category)
	}
}

func assertFilingJ23ListedOverride(t *testing.T, resp httpResult, obligation, note string) {
	t.Helper()
	if resp.Status != http.StatusOK {
		t.Fatalf("owner lists obligations status = %d, want 200; body=%s",
			resp.Status, resp.Body)
	}
	var page filing.ObligationPage
	journeyDecode(t, "owner lists overridden obligations", resp, &page)
	for _, item := range page.Obligations {
		if item.Reference == obligation {
			if item.EffectiveDueDate != "2027-03-22" || item.ExtensionOverride != true ||
				item.ExtensionReasonCategory != "statutory_override" {
				t.Fatalf("listed override = %+v", item)
			}
			if strings.Contains(string(resp.Body), note) {
				t.Fatalf("owner obligation list leaked internal note: %s", resp.Body)
			}
			return
		}
	}
	t.Fatalf("owner obligation list has no obligation %s: %+v", obligation, page.Obligations)
}

func assertFilingJ23StoredOverride(t *testing.T, a *app, requestRef string) {
	t.Helper()
	var override bool
	var category, next string
	if err := a.filingStore.QueryRow(t.Context(),
		`SELECT override, reason_category, new_due_date
		 FROM filing.obligation_extension WHERE request = $1`, requestRef).
		Scan(&override, &category, &next); err != nil {
		t.Fatalf("read override extension row: %v", err)
	}
	if !override || category != "statutory_override" || next != "2027-03-22" {
		t.Fatalf("stored override row = override %v category %q due %s",
			override, category, next)
	}
}

func assertFilingJ23Events(t *testing.T, a *app) {
	t.Helper()
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionObligationDueDateChanged)); got != 2 {
		t.Fatalf("due date events = %d, want 2 (extension and override)", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionFilingExtensionDecision)); got != 2 {
		t.Fatalf("extension decision events = %d, want 2", got)
	}
}
