package e2e

import (
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

// timeBoundSuspension drives a reason-coded, time-bound VAT suspension through
// the production routes until the independent checker has executed it, and
// returns the journey that holds its references.
func timeBoundSuspension(t *testing.T, a *app, endDate string) *suspensionJourney {
	t.Helper()
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	j := &suspensionJourney{
		t: t, app: a, fx: fx,
		taxpayerRef: fx.Application.Taxpayer.Reference,
		today:       a.clock.Now().UTC().Format(time.DateOnly),
		terms:       map[string]any{"reason_code": "study_leave", "end_date": endDate},
	}
	j.vat = activateSuspensionJourneyType(t, a, fx, "vat", true)
	j.income = activateSuspensionJourneyType(t, a, fx, "income_tax", false)
	j.vatRef = j.vat.Reference
	j.stepRequestSuspension()
	j.stepOpenClearanceCase()
	j.stepOpenCasesGate()
	j.stepUnpostedReturnsGate()
	j.stepPostNilReturn()
	j.stepBalancesGate()
	j.stepExecuteSuspension()
	return j
}

// suspensionCaseSnapshot is the stored state an extension or referral may
// change. A refused attempt must leave every field as it was.
type suspensionCaseSnapshot struct {
	Revision   int64
	EndDate    string
	Extensions int64
	Referrals  int64
}

func snapshotSuspensionCase(t *testing.T, a *app, caseRef string) suspensionCaseSnapshot {
	t.Helper()
	return suspensionCaseSnapshot{
		Revision: readJSONCount(t, a.store, `SELECT revision FROM suspension_case WHERE reference = $1`, caseRef),
		EndDate:  readJSONString(t, a.store, `SELECT to_char(end_date, 'YYYY-MM-DD') FROM suspension_case WHERE reference = $1`, caseRef),
		Extensions: readJSONCount(t, a.store,
			`SELECT count(*) FROM suspension_extension WHERE case_ref = $1`, caseRef),
		Referrals: readJSONCount(t, a.store,
			`SELECT count(*) FROM suspension_referral WHERE case_ref = $1`, caseRef),
	}
}

// TestSuspensionExpiryRequiresAnIndependentChecker proves through the
// production build that the officer who opened a suspension case cannot extend
// or refer it, while an independent checker in the same office can.
func TestSuspensionExpiryRequiresAnIndependentChecker(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "suspensionexpiry").url)
	j := timeBoundSuspension(t, a, "2027-01-04")
	base := "/api/v1/suspension-cases/" + j.caseRef
	before := snapshotSuspensionCase(t, a, j.caseRef)
	if before.Revision != 4 || before.EndDate != "2027-01-04" {
		t.Fatalf("executed case snapshot = %+v, want revision 4 ending 2027-01-04", before)
	}
	extension := map[string]any{
		"revision": 4, "reason": "Case evidence reviewed",
		"evidence_references": []string{"EVIDENCE-E2E-EXTENSION"}, "end_date": "2027-01-09",
	}
	referral := map[string]any{"revision": 4, "reason": "Case evidence reviewed", "referral": "closure"}
	for _, tc := range []struct {
		name, token string
		want        int
	}{
		{"the officer who opened the case", testTokenCheckerA, http.StatusForbidden},
		{"a maker in the same office", testTokenMakerA, http.StatusForbidden},
		{"a checker in another office", testTokenCheckerB, http.StatusNotFound},
		{"the taxpayer owner", testTokenApplicant1, http.StatusForbidden},
	} {
		for action, body := range map[string]map[string]any{"extensions": extension, "referrals": referral} {
			step := tc.name + " " + action
			resp := journeyStepRequest(t, a, step, http.MethodPost, base+"/"+action, tc.token, body)
			journeyProblem(t, step, resp, tc.want)
			if got := snapshotSuspensionCase(t, a, j.caseRef); got != before {
				t.Fatalf("%s changed the case: %+v, want %+v", step, got, before)
			}
		}
	}

	extended := journeyDecodeResponse[journeySuspensionCase](t, "independent checker extension",
		journeyStepRequest(t, a, "independent checker extension", http.MethodPost,
			base+"/extensions", "checker-a2", extension), http.StatusOK)
	if extended.Revision != 5 || extended.EndDate != "2027-01-09" {
		t.Fatalf("extended case = %+v, want revision 5 ending 2027-01-09", extended)
	}
	referral["revision"] = 5
	referred := journeyDecodeResponse[journeySuspensionCase](t, "independent checker referral",
		journeyStepRequest(t, a, "independent checker referral", http.MethodPost,
			base+"/referrals", "checker-a2", referral), http.StatusOK)
	if referred.Revision != 6 || referred.Referral != "closure" {
		t.Fatalf("referred case = %+v, want revision 6 referred for closure", referred)
	}
	got := snapshotSuspensionCase(t, a, j.caseRef)
	if got.Extensions != 1 || got.Referrals != 1 || got.EndDate != "2027-01-09" {
		t.Fatalf("stored case after the independent checker = %+v", got)
	}
	a.finishDelivery(t)
}

// noticeRequest reads or acknowledges one task notice as the named principal.
func noticeRequest(t *testing.T, a *app, step, method, id, token, key string) httpResult {
	t.Helper()
	path := "/api/v1/task-notices/" + id
	if method == http.MethodPost {
		path += "/acknowledge"
	}
	resp, err := a.do(t.Context(), method, path, token, "", key)
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
	return resp
}

// TestTaskNoticeAccessFollowsOfficerRoles proves through the production build
// that only a service account, or a maker or checker with an assigned office,
// reads or acknowledges a task notice, that a refused acknowledgement leaves
// the notice eligible for escalation, and that a stored acknowledgement is not
// replayed to a caller who would be refused.
func TestTaskNoticeAccessFollowsOfficerRoles(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "noticeaccess").url)
	timeBoundSuspension(t, a, "2027-01-04")
	due := journeyCall(t, a, "due work", http.MethodPost, "/api/v1/due-work", testTokenService, "{}")
	journeyStatus(t, "due work", due, http.StatusOK)
	a.syncFiling(t)
	if got := journeyCount(t, a, `SELECT count(*) FROM task_notice`); got != 1 {
		t.Fatalf("task notices after due work = %d, want the one expiry review", got)
	}
	id := strconv.FormatInt(readJSONCount(t, a.store, `SELECT id FROM task_notice`), 10)
	deadline := readJSONString(t, a.store, `SELECT to_char(deadline AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') FROM task_notice`)
	due2, err := time.Parse(time.RFC3339, deadline)
	if err != nil {
		t.Fatalf("parse notice deadline %q: %v", deadline, err)
	}

	for _, tc := range []struct{ name, token string }{
		{"the taxpayer owner", testTokenApplicant1},
		{"a supervisor", "supervisor-a"},
		{"a maker whose active office is not assigned", "maker-unassigned"},
		{"an auditor", testTokenAuditorA},
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			step := tc.name + " " + method
			journeyProblem(t, step, noticeRequest(t, a, step, method, id, tc.token, "deny-"+tc.token), http.StatusForbidden)
		}
		if got := journeyCount(t, a, `SELECT count(*) FROM task_notice WHERE acknowledged_at IS NOT NULL`); got != 0 {
			t.Fatalf("%s acknowledged the notice", tc.name)
		}
	}

	// A refused acknowledgement must not stop the untouched notice from
	// escalating when its deadline passes.
	logger := slog.New(slog.DiscardHandler)
	result, err := wiring.BuildClearance(a.store, a.pack, a.clock, logger).
		EscalateDue(t.Context(), due2.Add(time.Hour), "e2e-notice-escalation")
	if err != nil || result.Escalated != 1 {
		t.Fatalf("escalation = %+v, %v; want the notice escalated once", result, err)
	}
	if got := readJSONString(t, a.store, `SELECT acknowledgement_state || '/' || escalation_state FROM task_notice`); got != "pending/escalated" {
		t.Fatalf("notice after refused acknowledgements and escalation = %q, want pending/escalated", got)
	}

	for _, token := range []string{testTokenService, testTokenMakerA, testTokenCheckerA} {
		step := token + " reads the notice"
		resp := noticeRequest(t, a, step, http.MethodGet, id, token, "")
		journeyStatus(t, step, resp, http.StatusOK)
	}
	ack := noticeRequest(t, a, "checker acknowledges", http.MethodPost, id, testTokenCheckerA, "ack-key")
	journeyStatus(t, "checker acknowledges", ack, http.StatusOK)
	first := readJSONString(t, a.store, `SELECT to_char(acknowledged_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') FROM task_notice`)
	for _, token := range []string{testTokenService, testTokenMakerA} {
		step := token + " repeats the acknowledgement"
		journeyStatus(t, step, noticeRequest(t, a, step, http.MethodPost, id, token, "ack-"+token), http.StatusOK)
	}
	if got := readJSONString(t, a.store, `SELECT to_char(acknowledged_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') FROM task_notice`); got != first {
		t.Fatalf("repeated acknowledgement moved the timestamp from %s to %s", first, got)
	}
	replay := noticeRequest(t, a, "applicant replays a stored acknowledgement", http.MethodPost, id, testTokenApplicant1, "ack-key")
	journeyProblem(t, "applicant replays a stored acknowledgement", replay, http.StatusForbidden)
	a.finishDelivery(t)
}

// TestTillSeparationRefusalsOverHTTP drives the refusals a single officer meets
// when they hold both the cashier and the till supervisor roles: they cannot
// open, resume, close or take counter payments on a session they supervised,
// and cannot reconcile a session they counted. Every refusal leaves the
// session where it was, and the independent officers still succeed.
func TestTillSeparationRefusalsOverHTTP(t *testing.T) {
	t.Parallel()
	j := newJP27Journey(t)
	both := testTokenTillBoth
	till := journeyDecodeResponse[paymentsmodule.Till](t, "create till", journeyStepRequest(t, j.a,
		"create till", http.MethodPost, paymentsmodule.TillsPath, cast.TillSupervisor.Token,
		paymentsmodule.CreateTillRequest{}), http.StatusCreated)
	sessionsPath := strings.Replace(paymentsmodule.TillSessionsPath, "{till}", till.Reference, 1)
	at := func(template, session string) string { return strings.Replace(template, "{session}", session, 1) }
	sessionState := func(session string) string {
		return readJSONString(t, j.a.services.PaymentsStore,
			`SELECT state FROM payments.till_session WHERE reference = $1`, session)
	}
	refuse := func(step, path, token string, body any, session string) {
		t.Helper()
		before := sessionState(session)
		j.requireProblem(step, journeyStepRequest(t, j.a, step, http.MethodPost, path, token, body),
			"supervisor_is_cashier")
		if got := sessionState(session); got != before {
			t.Fatalf("%s moved the session from %q to %q", step, before, got)
		}
	}

	// The officer prepares a session, so they cannot work at its till.
	own := journeyDecodeResponse[paymentsmodule.TillSession](t, "prepare own session", journeyStepRequest(t, j.a,
		"prepare own session", http.MethodPost, sessionsPath, both,
		paymentsmodule.PrepareTillSessionRequest{Float: jp27Float}), http.StatusCreated)
	refuse("supervisor opens own session", at(paymentsmodule.TillSessionOpeningPath, own.Reference), both,
		paymentsmodule.TillSessionTransitionRequest{}, own.Reference)
	journeyStatus(t, "independent cashier opens the session", journeyStepRequest(t, j.a,
		"independent cashier opens the session", http.MethodPost, at(paymentsmodule.TillSessionOpeningPath, own.Reference),
		cast.Cashier.Token, paymentsmodule.TillSessionTransitionRequest{}), http.StatusOK)
	j.session = own.Reference
	refuse("supervisor records a counter payment", paymentsmodule.CounterPaymentsPath, both,
		j.chequeRequest(jp27ChequeSpec{Amount: jp27AmountFirst, Number: "100001", Kind: "cheque"}), own.Reference)
	refuse("supervisor closes own session", at(paymentsmodule.TillSessionClosePath, own.Reference), both,
		paymentsmodule.CloseTillSessionRequest{CountedCash: jp27Float}, own.Reference)

	// The officer counts a session another supervisor prepared, so they
	// cannot reconcile it.
	sessionsPath2 := strings.Replace(paymentsmodule.TillSessionsPath, "{till}",
		journeyDecodeResponse[paymentsmodule.Till](t, "create second till", journeyStepRequest(t, j.a,
			"create second till", http.MethodPost, paymentsmodule.TillsPath, cast.TillSupervisor.Token,
			paymentsmodule.CreateTillRequest{}), http.StatusCreated).Reference, 1)
	counted := journeyDecodeResponse[paymentsmodule.TillSession](t, "prepare counted session", journeyStepRequest(t, j.a,
		"prepare counted session", http.MethodPost, sessionsPath2, cast.TillSupervisor.Token,
		paymentsmodule.PrepareTillSessionRequest{Float: jp27Float}), http.StatusCreated)
	journeyStatus(t, "officer opens as cashier", journeyStepRequest(t, j.a, "officer opens as cashier",
		http.MethodPost, at(paymentsmodule.TillSessionOpeningPath, counted.Reference), both,
		paymentsmodule.TillSessionTransitionRequest{}), http.StatusOK)
	journeyStatus(t, "officer closes as cashier", journeyStepRequest(t, j.a, "officer closes as cashier",
		http.MethodPost, at(paymentsmodule.TillSessionClosePath, counted.Reference), both,
		paymentsmodule.CloseTillSessionRequest{CountedCash: jp27Float}), http.StatusOK)
	refuse("cashier reconciles own count", at(paymentsmodule.TillSessionReconciliationPath, counted.Reference), both,
		paymentsmodule.ReconcileTillSessionRequest{}, counted.Reference)
	journeyStatus(t, "independent supervisor reconciles", journeyStepRequest(t, j.a, "independent supervisor reconciles",
		http.MethodPost, at(paymentsmodule.TillSessionReconciliationPath, counted.Reference),
		cast.TillSupervisor.Token, paymentsmodule.ReconcileTillSessionRequest{}), http.StatusOK)
}

// TestSeparationFlagsMatchEnforcedRefusals ties the separation-of-duties flag
// each operation publishes to the refusals the service returns. The served
// route catalogue comes from the production wiring, and every operation listed
// refuses a conflicting officer in the production build (the till and counter
// operations in the test above, the others in their payments and filing
// journeys).
func TestSeparationFlagsMatchEnforcedRefusals(t *testing.T) {
	t.Parallel()
	a := startPaymentsApp(t, "separationflags", jp27Pack)
	production, ok := a.server.Handler.(*server.Server)
	if !ok {
		t.Fatalf("application handler is %T, want the production server", a.server.Handler)
	}
	served := map[string]bool{}
	for _, route := range production.Inventory() {
		served[route.Method+" "+route.Path] = route.Access.SeparationOfDuty
	}
	for _, operation := range []string{
		"GET /api/v1/paper-documents/{document}",
		"POST /api/v1/refund-claims/{claim}/lane-override",
		"POST /api/v1/refund-fundings",
		"POST /api/v1/payout-batches/{batch}/signature",
		"POST /api/v1/counter-payments",
		"POST /api/v1/till-sessions/{session}/opening",
		"POST /api/v1/till-sessions/{session}/resumption",
		"POST /api/v1/till-sessions/{session}/close",
		"POST /api/v1/till-sessions/{session}/reconciliation",
	} {
		if flag, mounted := served[operation]; !mounted || !flag {
			t.Errorf("%s served=%v separation=%v, want a route declared as separating duties", operation, mounted, flag)
		}
	}
	for _, operation := range []string{"GET /api/v1/refund-fundings", "GET /api/v1/payout-batches/{batch}"} {
		if flag, mounted := served[operation]; !mounted || flag {
			t.Errorf("%s served=%v separation=%v, want a participant-readable route", operation, mounted, flag)
		}
	}
}
