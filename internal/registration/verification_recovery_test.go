package registration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// R11c evidence. Every test drives the behaviour through the entry points the
// running service uses: owner submission and checker routes, the provider
// result route signed in as the service principal, and the retry pass the
// event-delivery loop runs on every poll (DispatchDueChecks, wired in
// cmd/civiclevy). Time moves only through the injected clock.

var (
	checkerAPrincipal = auth.Principal{
		ID:      domain.PrincipalID("principal-checker-a"),
		Roles:   []auth.Role{auth.RoleChecker},
		Office:  auth.Office("A"),
		Offices: []auth.Office{"A"},
	}
	servicePrincipal = auth.Principal{
		ID:      domain.PrincipalID("principal-service"),
		Roles:   []auth.Role{auth.RoleService},
		Office:  auth.Office("A"),
		Offices: []auth.Office{"A"},
	}
	ownerPrincipal = auth.Principal{
		ID:    domain.PrincipalID("principal-owner"),
		Roles: []auth.Role{auth.RoleApplicant},
	}
)

const (
	testRetryDelay1  = 60 * time.Second
	testRetryDelay2  = 300 * time.Second
	testCheckTimeout = 2 * time.Second

	civilPendingHold   = "civil_verification_pending"
	civilExhaustedHold = "civil_verification_exhausted"
	r11cProof          = "PROOF12345"
)

func listProviderAttempts(t *testing.T, s *testServer, application, provider string) []CheckAttempt {
	t.Helper()
	rows, err := s.store.Query(t.Context(),
		`SELECT `+checkAttemptColumns+` FROM verification_check
		 WHERE application = $1 AND provider = $2
		 ORDER BY cycle, attempt, id`,
		application, provider,
	)
	if err != nil {
		t.Fatalf("list provider attempts: %v", err)
	}
	defer rows.Close()
	out := make([]CheckAttempt, 0)
	for rows.Next() {
		attempt, scanErr := scanCheckAttempt(rows)
		if scanErr != nil {
			t.Fatalf("scan provider attempt: %v", scanErr)
		}
		out = append(out, attempt)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate provider attempts: %v", err)
	}
	return out
}

func readRegistration(t *testing.T, s *testServer, reference string) Application {
	t.Helper()
	rec := s.request(t, tokenOwner, http.MethodGet, "/api/v1/registrations/"+reference, "", "")
	assertStatus(t, rec, http.StatusOK)
	return decodeApp(t, rec)
}

func hasHold(app Application, hold string) bool {
	return slices.Contains(app.Holds, hold)
}

// requireDueProcessed calls ProcessDueChecks directly so white-box tests can
// assert the processed count. New evidence drives r11cRetryPassAt instead.
func requireDueProcessed(t *testing.T, s *testServer, mc *mutableClock, at time.Time, requestID string, want int) {
	t.Helper()
	res, err := processDueAt(t, s, mc, at, requestID)
	if err != nil || res.Processed != want {
		t.Fatalf("%s ProcessDueChecks = %+v/%v, want %d", requestID, res, err, want)
	}
}

func verificationCyclePath(reference string) string {
	return "/api/v1/registrations/" + reference + "/verification-cycles"
}

func verificationResultPath(reference string) string {
	return "/api/v1/registrations/" + reference + "/verification-results"
}

// r11cRetryPassAt advances the service clock and runs the retry pass the
// event-delivery loop runs on every poll.
func r11cRetryPassAt(t *testing.T, s *testServer, mc *mutableClock, at time.Time) {
	t.Helper()
	mc.Set(at)
	if err := s.svc.DispatchDueChecks(t.Context()); err != nil {
		t.Fatalf("verification retry pass at %s: %v", at.Format(time.RFC3339Nano), err)
	}
}

func r11cResult(revision, cycle, attempt int, provider, outcome string) map[string]any {
	body := map[string]any{
		"revision": revision, "provider": provider, "cycle": cycle, "attempt": attempt, "outcome": outcome,
	}
	if outcome == CheckOutcomePassed {
		body["evidence_token"] = r11cProof
	}
	return body
}

func r11cCycle(revision int, provider, reason string) map[string]any {
	body := map[string]any{"revision": revision, "reason": reason}
	if provider != "" {
		body["provider"] = provider
	}
	return body
}

func postVerificationResult(t *testing.T, s *testServer, token, reference string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return s.request(t, token, http.MethodPost, verificationResultPath(reference), mustJSON(t, body), "")
}

func decodeCheckReceipt(t *testing.T, rec *httptest.ResponseRecorder) CheckResultReceipt {
	t.Helper()
	var receipt CheckResultReceipt
	if err := json.Unmarshal(rec.Body.Bytes(), &receipt); err != nil {
		t.Fatalf("decode check result receipt: %v body=%s", err, rec.Body.String())
	}
	return receipt
}

func requireSlice[T comparable](t *testing.T, label string, got, want []T) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
}

func sortedHolds(app Application) []string {
	return slices.Sorted(slices.Values(app.Holds))
}

func outcomesOf(attempts []CheckAttempt) []string {
	out := make([]string, 0, len(attempts))
	for _, a := range attempts {
		out = append(out, a.Outcome)
	}
	return out
}

// civilHistory lists one column of the civil check's history rows for an
// application and action, oldest first.
func civilHistory(t *testing.T, s *testServer, column, reference, action string) []string {
	t.Helper()
	rows, err := s.store.Query(t.Context(),
		`SELECT `+column+` FROM history_record WHERE target = $1 AND action = $2 AND purpose = 'civil' ORDER BY id`,
		reference, action)
	if err != nil {
		t.Fatalf("query %s history: %v", action, err)
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatalf("scan %s history: %v", action, err)
		}
		out = append(out, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate %s history: %v", action, err)
	}
	return out
}

// submitR11cApplication submits an owner application for Ada Lovelace. With
// duplicate set, an earlier submitted application for the same name gives the
// new one an independent possible-match hold.
func submitR11cApplication(t *testing.T, s *testServer, duplicate bool) Application {
	t.Helper()
	document := "000000001"
	if duplicate {
		existing := createDraft(t, s, tokenOther, "individual", purposeFull, individualWith("000000001", "Ada", "Lovelace"))
		assertStatus(t, submitDraft(t, s, tokenOther, existing.Reference, 1, ""), http.StatusOK)
		document = "000000002"
	}
	draft := createDraft(t, s, tokenOwner, "individual", purposeFull, individualWith(document, "Ada", "Lovelace"))
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	return decodeApp(t, rec)
}

type r11cStep struct {
	name      string
	at        time.Time
	attempts  int
	outcome   string
	exhausted bool
}

// r11cOutageSteps lists the clock instants of one bounded cycle and the latest
// civil attempt expected after the retry pass at each. Immediate failures
// retry at +60s and +300s; a provider that never answers is first expired at
// its 2s deadline.
func r11cOutageSteps(outcome string, silent bool) ([]r11cStep, []string, int) {
	t0 := fixedInstant
	if !silent {
		retry1 := t0.Add(testRetryDelay1)
		retry2 := retry1.Add(testRetryDelay2)
		return []r11cStep{
			{"one second before the first retry", retry1.Add(-time.Second), 1, outcome, false},
			{"first retry deadline", retry1, 2, outcome, false},
			{"second retry deadline", retry2, 3, outcome, true},
			{"a day after exhaustion", retry2.Add(24 * time.Hour), 3, outcome, true},
		}, []string{outcome, outcome, outcome}, 2
	}
	deadline1 := t0.Add(testCheckTimeout)
	retry1 := deadline1.Add(testRetryDelay1)
	deadline2 := retry1.Add(testCheckTimeout)
	retry2 := deadline2.Add(testRetryDelay2)
	deadline3 := retry2.Add(testCheckTimeout)
	return []r11cStep{
		{"just before the first deadline", deadline1.Add(-time.Nanosecond), 1, CheckOutcomePending, false},
		{"first deadline", deadline1, 1, CheckOutcomeTimeout, false},
		{"first retry deadline", retry1, 2, CheckOutcomePending, false},
		{"second deadline", deadline2, 2, CheckOutcomeTimeout, false},
		{"second retry deadline", retry2, 3, CheckOutcomePending, false},
		{"third deadline", deadline3, 3, CheckOutcomeTimeout, true},
		{"a day after exhaustion", deadline3.Add(24 * time.Hour), 3, CheckOutcomeTimeout, true},
	}, []string{
		CheckOutcomePending, CheckOutcomeTimeout, CheckOutcomePending, CheckOutcomeTimeout,
		CheckOutcomePending, CheckOutcomeTimeout,
	}, 5
}

// TestR11cPilotOutageRetriesThenReasonedCycle proves R11c acceptance case 1:
// given an unavailable provider, when the clock reaches both retry deadlines,
// the third failure leaves a visible hold and a reasoned new cycle recovers.
type r11cOutageCase struct {
	name, fault, outcome string
	silent, duplicate    bool
}

func TestR11cPilotOutageRetriesThenReasonedCycle(t *testing.T) {
	t.Parallel()
	for _, tc := range []r11cOutageCase{
		{name: "unavailable", fault: "unavailable", outcome: CheckOutcomeUnavailable},
		{name: "unavailable beside a duplicate hold", fault: "unavailable", outcome: CheckOutcomeUnavailable, duplicate: true},
		{name: "malformed reply", fault: "malformed", outcome: CheckOutcomeMalformed},
		{name: "unreadable reply", fault: "unreadable", outcome: CheckOutcomeMalformed},
		{name: "provider timeout reply", fault: "timeout", outcome: CheckOutcomeTimeout},
		{name: "empty reply", fault: "empty", outcome: CheckOutcomeMalformed},
		{name: "no reply before the deadline", fault: "pending", outcome: CheckOutcomeTimeout, silent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runR11cOutageCase(t, tc)
		})
	}
}

// runR11cOutageCase drives one fault through a full bounded cycle, the
// refused new-cycle requests and the reasoned recovery.
func runR11cOutageCase(t *testing.T, tc r11cOutageCase) {
	t.Helper()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	restored := s.svc.simulations[civil]
	s.svc.simulations[civil] = simulation{fault: tc.fault}
	app := submitR11cApplication(t, s, tc.duplicate)
	ref := app.Reference
	independent := []string{}
	if tc.duplicate {
		independent = []string{HoldPossibleMatch}
	}
	requireEqual(t, "submitted state", app.State, StateHeld)
	requireSlice(t, "submitted holds", sortedHolds(app), withHold(civilPendingHold, independent))

	steps, wantHistory, retryRows := r11cOutageSteps(tc.outcome, tc.silent)
	for _, step := range steps {
		r11cAssertOutageStep(t, s, mc, ref, step, independent)
	}
	requireSlice(t, "civil check history", civilHistory(t, s, "outcome", ref, verificationAction), wantHistory)
	requireEqual(t, "retry pass history rows", scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2 AND purpose = 'civil' AND actor = $3`,
		ref, verificationAction, retryDispatcher.ID), int64(retryRows))

	r11cAssertCycleRefusals(t, s, ref)

	s.svc.simulations[civil] = restored
	r11cAssertReasonedRecovery(t, s, ref, tc.duplicate, independent, wantHistory)
}

func withHold(hold string, independent []string) []string {
	return slices.Sorted(slices.Values(append([]string{hold}, independent...)))
}

// r11cAssertOutageStep runs the retry pass at one clock instant and checks the
// latest civil attempt and the hold the owner sees.
func r11cAssertOutageStep(t *testing.T, s *testServer, mc *mutableClock, ref string, step r11cStep, independent []string) {
	t.Helper()
	r11cRetryPassAt(t, s, mc, step.at)
	attempts := listProviderAttempts(t, s, ref, civil)
	requireEqual(t, step.name+": attempt rows", len(attempts), step.attempts)
	last := attempts[len(attempts)-1]
	requireEqual(t, step.name+": latest cycle/attempt", [2]int{last.Cycle, last.Attempt}, [2]int{1, step.attempts})
	requireEqual(t, step.name+": latest outcome", last.Outcome, step.outcome)
	requireEqual(t, step.name+": exhausted", last.Exhausted, step.exhausted)
	hold := civilPendingHold
	if step.exhausted {
		hold = civilExhaustedHold
		requireTrue(t, step.name+": exhausted attempt keeps no schedule", last.NextRetry == nil && last.Deadline == nil)
	}
	visible := readRegistration(t, s, ref)
	requireEqual(t, step.name+": visible state", visible.State, StateHeld)
	requireSlice(t, step.name+": visible holds", sortedHolds(visible), withHold(hold, independent))
}

// r11cAssertReasonedRecovery has an independent checker start a new cycle for
// the restored provider, then checks the recovery and the refused repeat.
func r11cAssertReasonedRecovery(t *testing.T, s *testServer, ref string, duplicate bool,
	independent, wantHistory []string) {
	t.Helper()
	bankBefore := listProviderAttempts(t, s, ref, bank)
	reason := "provider restored after outage"
	rec := s.request(t, tokenCheckerA, http.MethodPost, verificationCyclePath(ref),
		mustJSON(t, r11cCycle(1, civil, reason)), "")
	assertStatus(t, rec, http.StatusOK)
	recovered := decodeApp(t, rec)
	wantState := StateSubmitted
	if duplicate {
		wantState = StateHeld
	}
	requireEqual(t, "recovered state", recovered.State, wantState)
	requireSlice(t, "recovered holds", sortedHolds(recovered), independent)
	requireSlice(t, "visible holds after recovery", sortedHolds(readRegistration(t, s, ref)), independent)
	attempts := listProviderAttempts(t, s, ref, civil)
	requireEqual(t, "attempt rows after new cycle", len(attempts), 4)
	latest := attempts[3]
	requireEqual(t, "new cycle attempt", [2]int{latest.Cycle, latest.Attempt}, [2]int{2, 1})
	requireEqual(t, "new cycle outcome", latest.Outcome, CheckOutcomePassed)
	requireTrue(t, "new cycle attempt keeps no schedule", !latest.Exhausted && latest.NextRetry == nil && latest.Deadline == nil)
	requireSlice(t, "civil check history after recovery",
		civilHistory(t, s, "outcome", ref, verificationAction), append(wantHistory, CheckOutcomePassed))
	requireEqual(t, "authorised cycle history", scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2
		 AND reason = $3 AND actor = 'principal-checker-a' AND purpose = 'civil'`,
		ref, ActionCheckCycleAuthorised, reason), int64(1))
	if bankAfter := listProviderAttempts(t, s, ref, bank); !reflect.DeepEqual(bankAfter, bankBefore) {
		t.Fatalf("unrelated bank attempts changed: before=%+v after=%+v", bankBefore, bankAfter)
	}
	if duplicate {
		requireEqual(t, "open duplicate candidates", scalarInt(t, s.store,
			`SELECT count(*) FROM review_candidate WHERE application = $1 AND revision = 1 AND resolution = 'open'`,
			ref), int64(1))
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, verificationCyclePath(ref),
		mustJSON(t, r11cCycle(1, civil, reason)), ""), http.StatusConflict)
	requireEqual(t, "attempt rows after refused repeat", len(listProviderAttempts(t, s, ref, civil)), 4)
}

// r11cAssertCycleRefusals checks that refused new-cycle requests change no
// attempt and record no authorisation.
func r11cAssertCycleRefusals(t *testing.T, s *testServer, ref string) {
	t.Helper()
	reason := "provider restored after outage"
	for _, tc := range []struct {
		name, token string
		body        map[string]any
		status      int
	}{
		{"applicant", tokenOwner, r11cCycle(1, civil, reason), http.StatusForbidden},
		{"maker", tokenMakerA, r11cCycle(1, civil, reason), http.StatusForbidden},
		{"service principal", tokenService, r11cCycle(1, civil, reason), http.StatusForbidden},
		{"blank reason", tokenCheckerA, r11cCycle(1, civil, "  "), http.StatusUnprocessableEntity},
		{"missing revision", tokenCheckerA, map[string]any{"provider": civil, "reason": reason}, http.StatusUnprocessableEntity},
		{"stale revision", tokenCheckerA, r11cCycle(99, civil, reason), http.StatusConflict},
		{"unknown provider", tokenCheckerA, r11cCycle(1, "unknown", reason), http.StatusUnprocessableEntity},
		{"check not exhausted", tokenCheckerA, r11cCycle(1, bank, reason), http.StatusConflict},
	} {
		rec := s.request(t, tc.token, http.MethodPost, verificationCyclePath(ref), mustJSON(t, tc.body), "")
		if rec.Code != tc.status {
			t.Fatalf("%s new cycle status = %d, want %d: %s", tc.name, rec.Code, tc.status, rec.Body.String())
		}
	}
	requireEqual(t, "attempt rows after refused cycles", len(listProviderAttempts(t, s, ref, civil)), 3)
	requireEqual(t, "authorised cycles after refusals", scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`, ref, ActionCheckCycleAuthorised), int64(0))
}

// returnAndResubmitCorrection has a checker return revision 1 and the owner
// correct the contact and resubmit revision 2.
func returnAndResubmitCorrection(t *testing.T, s *testServer, reference string) Application {
	t.Helper()
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(reference),
		actionBody(t, 1, "correct contact"), ""), http.StatusOK)
	corrected := individualWith("000000002", "Ada", "Lovelace")
	corrected["contact"] = map[string]any{"email": "ada.corrected@example.test", "phone": "+12345678"}
	rec := s.request(t, tokenOwner, http.MethodPost, revisePath(reference),
		mustJSON(t, map[string]any{"revision": 1, "reason": "correct contact", "profile": corrected}), "")
	assertStatus(t, rec, http.StatusOK)
	requireEqual(t, "revised revision", decodeApp(t, rec).Revision, 2)
	rec = submitDraft(t, s, tokenOwner, reference, 2, "")
	assertStatus(t, rec, http.StatusOK)
	return decodeApp(t, rec)
}

// TestR11cPilotCorrectedApplicationIgnoresOldSuccess proves R11c acceptance
// case 2: given a corrected application with a duplicate hold, when an old
// success arrives and the new check later matches, only the current check
// clears and the duplicate hold remains.
func TestR11cPilotCorrectedApplicationIgnoresOldSuccess(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	_ = useMutableClock(t, s)
	s.svc.simulations[civil] = simulation{fault: "pending"}
	held := submitR11cApplication(t, s, true)
	ref := held.Reference
	requireSlice(t, "first submission holds", sortedHolds(held), []string{civilPendingHold, HoldPossibleMatch})
	resubmitted := returnAndResubmitCorrection(t, s, ref)
	requireEqual(t, "resubmitted state", resubmitted.State, StateHeld)
	requireSlice(t, "resubmitted holds", sortedHolds(resubmitted), []string{civilPendingHold, HoldPossibleMatch})
	attempts := listProviderAttempts(t, s, ref, civil)
	requireSlice(t, "attempt revisions", []int{attempts[0].Revision, attempts[1].Revision}, []int{1, 2})

	pendingBoth := []string{CheckOutcomePending, CheckOutcomePending}
	clearedCurrent := []string{CheckOutcomePending, CheckOutcomePassed}
	duplicateOnly := []string{HoldPossibleMatch}
	duplicateAndCheck := []string{civilPendingHold, HoldPossibleMatch}
	steps := []struct {
		name, token string
		body        map[string]any
		status      int
		applied     bool
		holds       []string
		outcomes    []string
		ignored     int64
	}{
		{"old revision success", tokenService, r11cResult(1, 1, 1, civil, CheckOutcomePassed), http.StatusConflict, false, duplicateAndCheck, pendingBoth, 1},
		{"unknown attempt", tokenService, r11cResult(2, 9, 9, civil, CheckOutcomePassed), http.StatusConflict, false, duplicateAndCheck, pendingBoth, 2},
		{"zero revision", tokenService, r11cResult(0, 1, 1, civil, CheckOutcomePassed), http.StatusUnprocessableEntity, false, duplicateAndCheck, pendingBoth, 2},
		{"missing attempt identity", tokenService, map[string]any{"revision": 2, "provider": civil, "outcome": "passed"}, http.StatusUnprocessableEntity, false, duplicateAndCheck, pendingBoth, 2},
		{"unknown field", tokenService, map[string]any{"revision": 2, "provider": civil, "cycle": 1, "attempt": 1, "outcome": "passed", "basis_reference": "untrusted"}, http.StatusBadRequest, false, duplicateAndCheck, pendingBoth, 2},
		{"applicant cannot post a verdict", tokenOwner, r11cResult(2, 1, 1, civil, CheckOutcomePassed), http.StatusForbidden, false, duplicateAndCheck, pendingBoth, 2},
		{"checker cannot post a verdict", tokenCheckerA, r11cResult(2, 1, 1, civil, CheckOutcomePassed), http.StatusForbidden, false, duplicateAndCheck, pendingBoth, 2},
		{"current success", tokenService, r11cResult(2, 1, 1, civil, CheckOutcomePassed), http.StatusOK, true, duplicateOnly, clearedCurrent, 2},
		{"repeated current success", tokenService, r11cResult(2, 1, 1, civil, CheckOutcomePassed), http.StatusOK, false, duplicateOnly, clearedCurrent, 3},
		{"late conflicting failure", tokenService, r11cResult(2, 1, 1, civil, CheckOutcomeFailed), http.StatusConflict, false, duplicateOnly, clearedCurrent, 4},
	}
	for _, step := range steps {
		rec := postVerificationResult(t, s, step.token, ref, step.body)
		if rec.Code != step.status {
			t.Fatalf("%s status = %d, want %d: %s", step.name, rec.Code, step.status, rec.Body.String())
		}
		if step.status == http.StatusOK {
			receipt := decodeCheckReceipt(t, rec)
			requireEqual(t, step.name+": applied", receipt.Applied, step.applied)
			requireEqual(t, step.name+": receipt attempt", [3]int{receipt.Attempt.Revision, receipt.Attempt.Cycle, receipt.Attempt.Attempt}, [3]int{2, 1, 1})
			requireEqual(t, step.name+": receipt outcome", receipt.Attempt.Outcome, CheckOutcomePassed)
		}
		visible := readRegistration(t, s, ref)
		requireEqual(t, step.name+": visible state", visible.State, StateHeld)
		requireSlice(t, step.name+": visible holds", sortedHolds(visible), step.holds)
		requireSlice(t, step.name+": civil attempt outcomes", outcomesOf(listProviderAttempts(t, s, ref, civil)), step.outcomes)
		requireEqual(t, step.name+": ignored result audit rows", scalarInt(t, s.store,
			`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`, ref, ActionCheckResultIgnored), step.ignored)
		requireEqual(t, step.name+": open duplicate candidates", scalarInt(t, s.store,
			`SELECT count(*) FROM review_candidate WHERE application = $1 AND revision = 2 AND resolution = 'open'`, ref), int64(1))
	}
	requireSlice(t, "ignored result reasons", civilHistory(t, s, "reason", ref, ActionCheckResultIgnored),
		[]string{"superseded_revision", "unknown_attempt", "repeated_result", "late_result"})
	requireEqual(t, "revision 2 check history", scalarString(t, s.store,
		`SELECT string_agg(outcome, ',' ORDER BY id) FROM history_record
		 WHERE target = $1 AND action = $2 AND purpose = 'civil' AND target_revision = 2`, ref, verificationAction),
		"pending,passed")
}

// TestR11cPilotLateResultsWithinOneRevision covers results that arrive while
// the retry pass is still working on the same revision.
func TestR11cPilotLateResultsWithinOneRevision(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fault string
		run   func(t *testing.T, s *testServer, mc *mutableClock, ref string)
	}{
		{"superseded attempt after a retry", "unavailable", r11cSupersededAttempt},
		{"malformed verdict schedules a bounded retry", "pending", r11cMalformedVerdictRetries},
		{"failure after submission returns to held", "pending", r11cFailureAfterSubmission},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			mc := useMutableClock(t, s)
			s.svc.simulations[civil] = simulation{fault: tc.fault}
			tc.run(t, s, mc, submitR11cApplication(t, s, false).Reference)
		})
	}
}

func r11cSupersededAttempt(t *testing.T, s *testServer, mc *mutableClock, ref string) {
	t.Helper()
	s.svc.simulations[civil] = simulation{fault: "pending"}
	r11cRetryPassAt(t, s, mc, fixedInstant.Add(testRetryDelay1))
	requireSlice(t, "attempts after retry", outcomesOf(listProviderAttempts(t, s, ref, civil)),
		[]string{CheckOutcomeUnavailable, CheckOutcomePending})
	assertStatus(t, postVerificationResult(t, s, tokenService, ref, r11cResult(1, 1, 1, civil, CheckOutcomePassed)),
		http.StatusConflict)
	visible := readRegistration(t, s, ref)
	requireSlice(t, "holds after superseded result", sortedHolds(visible), []string{civilPendingHold})
	requireSlice(t, "attempts after superseded result", outcomesOf(listProviderAttempts(t, s, ref, civil)),
		[]string{CheckOutcomeUnavailable, CheckOutcomePending})
	rec := postVerificationResult(t, s, tokenService, ref, r11cResult(1, 1, 2, civil, CheckOutcomePassed))
	assertStatus(t, rec, http.StatusOK)
	requireTrue(t, "current attempt applied", decodeCheckReceipt(t, rec).Applied)
	done := readRegistration(t, s, ref)
	requireEqual(t, "state after current result", done.State, StateSubmitted)
	requireSlice(t, "holds after current result", sortedHolds(done), []string{})
	requireSlice(t, "ignored reasons", civilHistory(t, s, "reason", ref, ActionCheckResultIgnored),
		[]string{"superseded_attempt"})
}

func r11cMalformedVerdictRetries(t *testing.T, s *testServer, mc *mutableClock, ref string) {
	t.Helper()
	rec := postVerificationResult(t, s, tokenService, ref, r11cResult(1, 1, 1, civil, "not-a-valid-reply"))
	assertStatus(t, rec, http.StatusOK)
	receipt := decodeCheckReceipt(t, rec)
	requireTrue(t, "malformed verdict applied", receipt.Applied)
	requireEqual(t, "malformed outcome", receipt.Attempt.Outcome, CheckOutcomeMalformed)
	requireTrue(t, "first malformed failure not exhausted", !receipt.Attempt.Exhausted)
	requireTrue(t, "retry scheduled at the first delay",
		receipt.Attempt.NextRetry != nil && receipt.Attempt.NextRetry.Equal(fixedInstant.Add(testRetryDelay1)))
	requireSlice(t, "holds after malformed verdict", sortedHolds(readRegistration(t, s, ref)), []string{civilPendingHold})
	requireEqual(t, "profile versions after malformed verdict", scalarInt(t, s.store,
		`SELECT count(*) FROM party_application_version WHERE application = $1`, ref), int64(1))
	assertStatus(t, postVerificationResult(t, s, tokenService, ref, r11cResult(1, 1, 1, civil, CheckOutcomePassed)),
		http.StatusConflict)
	s.svc.simulations[civil] = exampleSimulations()[civil]
	r11cRetryPassAt(t, s, mc, fixedInstant.Add(testRetryDelay1))
	requireSlice(t, "attempts after retry", outcomesOf(listProviderAttempts(t, s, ref, civil)),
		[]string{CheckOutcomeMalformed, CheckOutcomePassed})
	done := readRegistration(t, s, ref)
	requireEqual(t, "state after retry", done.State, StateSubmitted)
	requireSlice(t, "holds after retry", sortedHolds(done), []string{})
}

// r11cFailureAfterSubmission stages a submitted application that still has an
// open attempt, the state a hold cleared by another route can leave behind.
func r11cFailureAfterSubmission(t *testing.T, s *testServer, _ *mutableClock, ref string) {
	t.Helper()
	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_application SET state = 'submitted', holds = '{}' WHERE reference = $1`, ref); err != nil {
		t.Fatalf("stage submitted application: %v", err)
	}
	heldTransitions := `SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_held'
		AND previous_state = 'submitted' AND next_state = 'held'`
	before := scalarInt(t, s.store, heldTransitions, ref)
	rec := postVerificationResult(t, s, tokenService, ref, r11cResult(1, 1, 1, civil, CheckOutcomeMalformed))
	assertStatus(t, rec, http.StatusOK)
	requireTrue(t, "failure applied", decodeCheckReceipt(t, rec).Applied)
	visible := readRegistration(t, s, ref)
	requireEqual(t, "state after failure", visible.State, StateHeld)
	requireSlice(t, "holds after failure", sortedHolds(visible), []string{civilPendingHold})
	requireEqual(t, "submitted-to-held history rows", scalarInt(t, s.store, heldTransitions, ref), before+1)
}

// TestR11cConcurrentVerdictsApplyOnce posts the same bank verdict eight times
// at once after the civil check clears; exactly one post changes state.
func TestR11cConcurrentVerdictsApplyOnce(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	_ = useMutableClock(t, s)
	s.svc.simulations[civil] = simulation{fault: "pending"}
	s.svc.simulations[bank] = simulation{fault: "pending"}
	ref := submitR11cApplication(t, s, false).Reference
	requireSlice(t, "two pending holds", sortedHolds(readRegistration(t, s, ref)),
		[]string{"bank_verification_pending", civilPendingHold})
	assertStatus(t, postVerificationResult(t, s, tokenService, ref, r11cResult(1, 1, 1, civil, CheckOutcomePassed)),
		http.StatusOK)
	requireSlice(t, "holds after civil result", sortedHolds(readRegistration(t, s, ref)),
		[]string{"bank_verification_pending"})

	const workers = 8
	body := mustJSON(t, map[string]any{"revision": 1, "provider": bank, "cycle": 1, "attempt": 1, "outcome": "passed"})
	recs := make([]*httptest.ResponseRecorder, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			recs[i] = s.request(t, tokenService, http.MethodPost, verificationResultPath(ref), body, "")
		})
	}
	wg.Wait()
	applied := 0
	for i, rec := range recs {
		if rec.Code != http.StatusOK {
			t.Fatalf("concurrent post %d status = %d: %s", i, rec.Code, rec.Body.String())
		}
		if decodeCheckReceipt(t, rec).Applied {
			applied++
		}
	}
	requireEqual(t, "applied posts", applied, 1)
	done := readRegistration(t, s, ref)
	requireEqual(t, "state after concurrent posts", done.State, StateSubmitted)
	requireEqual(t, "held-to-submitted transitions", scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_submitted'
		 AND previous_state = 'held' AND next_state = 'submitted'`, ref), int64(1))
	requireSlice(t, "bank attempts", outcomesOf(listProviderAttempts(t, s, ref, bank)), []string{CheckOutcomePassed})
	requireEqual(t, "duplicate result audit rows", scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2 AND purpose = 'bank'`,
		ref, ActionCheckResultIgnored), int64(workers-1))
}

func TestR11cOutcomeNormalization(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		outcome, reason, wantOutcome, wantReason string
	}{
		{outcome: "", wantOutcome: CheckOutcomeMalformed, wantReason: "malformed_reply"},
		{outcome: "  ", wantOutcome: CheckOutcomeMalformed, wantReason: "malformed_reply"},
		{outcome: "garbled", reason: "raw detail", wantOutcome: CheckOutcomeMalformed, wantReason: "malformed_reply"},
		{outcome: CheckOutcomePassed, wantOutcome: CheckOutcomePassed, wantReason: CheckOutcomePassed},
		{outcome: CheckOutcomeFailed, reason: "mismatch", wantOutcome: CheckOutcomeFailed, wantReason: "mismatch"},
		{outcome: CheckOutcomeBlocked, wantOutcome: CheckOutcomeBlocked, wantReason: CheckOutcomeBlocked},
		{outcome: CheckOutcomeMissingEvidence, wantOutcome: CheckOutcomeMissingEvidence, wantReason: CheckOutcomeMissingEvidence},
		{outcome: CheckOutcomeInapplicable, wantOutcome: CheckOutcomeInapplicable, wantReason: CheckOutcomeInapplicable},
		{outcome: CheckOutcomeUnavailable, reason: "outage", wantOutcome: CheckOutcomeUnavailable, wantReason: "outage"},
		{outcome: CheckOutcomeTimeout, wantOutcome: CheckOutcomeTimeout, wantReason: CheckOutcomeTimeout},
		{outcome: CheckOutcomeMalformed, wantOutcome: CheckOutcomeMalformed, wantReason: "malformed_reply"},
	} {
		gotOutcome, gotReason := normalizeDeliveredOutcome(tc.outcome, tc.reason)
		if gotOutcome != tc.wantOutcome || gotReason != tc.wantReason {
			t.Fatalf("normalize(%q,%q) = %q/%q, want %q/%q", tc.outcome, tc.reason, gotOutcome, gotReason, tc.wantOutcome, tc.wantReason)
		}
	}
}

func TestR11cRecordedOutcomeFallbackWithoutAttemptRows(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	_ = useMutableClock(t, s)
	draft := createDraft(t, s, tokenOwner, "individual", purposeFull, individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	if _, err := s.store.Exec(t.Context(), `DELETE FROM verification_check WHERE application = $1`, draft.Reference); err != nil {
		t.Fatalf("delete attempt rows: %v", err)
	}
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	if completed := decodeApp(t, rec); completed.State != StateCompleted {
		t.Fatalf("fallback approval state = %s", completed.State)
	}
}

func TestR11cHelperDefaultsWithoutPack(t *testing.T) {
	t.Parallel()
	s := &Service{}
	if got := s.maxAttemptsPerCycle(); got != defaultCheckAttempts {
		t.Fatalf("maxAttemptsPerCycle without pack = %d", got)
	}
	if got := s.checkTimeout(); got != defaultCheckTimeoutSeconds*time.Second {
		t.Fatalf("checkTimeout without pack = %v", got)
	}
	if got := s.retryDelay(1); got != defaultCheckRetryDelay {
		t.Fatalf("retryDelay without pack = %v", got)
	}
	if got := s.checkBasis(verification{recipient: civil, purpose: "verify individual"}); got != "" {
		t.Fatalf("checkBasis without pack = %q", got)
	}
	if got := verificationHoldReason(civil, false); got != civilPendingHold {
		t.Fatalf("pending hold reason = %q", got)
	}
	if got := verificationHoldReason(civil, true); got != civilExhaustedHold {
		t.Fatalf("exhausted hold reason = %q", got)
	}
}
