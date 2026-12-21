package registration

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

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

func assertAttemptRetry(t *testing.T, attempt CheckAttempt, want time.Time) {
	t.Helper()
	if attempt.NextRetry == nil || !attempt.NextRetry.Equal(want) {
		t.Fatalf("attempt %d/%d next retry = %v, want %v", attempt.Cycle, attempt.Attempt, attempt.NextRetry, want)
	}
}

func assertNoRetry(t *testing.T, attempt CheckAttempt) {
	t.Helper()
	if attempt.NextRetry != nil || attempt.Deadline != nil {
		t.Fatalf("attempt %d/%d should have no retry/deadline: %+v", attempt.Cycle, attempt.Attempt, attempt)
	}
}

const (
	testRetryDelay1  = 60 * time.Second
	testRetryDelay2  = 300 * time.Second
	testCheckTimeout = 2 * time.Second
)

type outageCase struct {
	name, fault  string
	timeoutPath  bool
	firstOutcome string
}

func TestR11cOutageRecovery(t *testing.T) {
	t.Parallel()
	for _, tc := range []outageCase{
		{name: "unavailable", fault: "unavailable", firstOutcome: CheckOutcomeUnavailable},
		{name: "malformed", fault: "malformed", firstOutcome: CheckOutcomeMalformed},
		{name: "unreadable", fault: "unreadable", firstOutcome: CheckOutcomeMalformed},
		{name: "provider-timeout", fault: "timeout", firstOutcome: CheckOutcomeTimeout},
		{name: "empty-reply", fault: "empty", firstOutcome: CheckOutcomeMalformed},
		{name: "timeout", fault: "pending", timeoutPath: true, firstOutcome: CheckOutcomeTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runOutageRecoveryCase(t, tc)
		})
	}
}

func runOutageRecoveryCase(t *testing.T, tc outageCase) {
	t.Helper()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	original := s.svc.simulations[civil]
	s.svc.simulations[civil] = simulation{fault: tc.fault}
	reference := submitOutageApplication(t, s)
	assertInitialOutageAttempt(t, s, reference)
	if tc.timeoutPath {
		driveTimeoutOutage(t, s, mc, reference)
	} else {
		driveImmediateOutage(t, s, mc, reference, tc.firstOutcome)
	}
	assertOutageExhausted(t, s, mc, reference)
	assertCycleAuthorisationGuards(t, s, reference)
	assertOutageRecovery(t, s, reference, original)
}

func submitOutageApplication(t *testing.T, s *testServer) string {
	t.Helper()
	draft := createDraft(t, s, tokenOwner, "individual", purposeFull, individualWith("000000001", "Ada", "Lovelace"))
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.State != StateHeld || !hasHold(app, "civil_verification_pending") {
		t.Fatalf("submitted outage state=%s holds=%v", app.State, app.Holds)
	}
	return draft.Reference
}

func assertInitialOutageAttempt(t *testing.T, s *testServer, reference string) {
	t.Helper()
	attempts := listProviderAttempts(t, s, reference, civil)
	if len(attempts) != 1 || attempts[0].Cycle != 1 || attempts[0].Attempt != 1 || attempts[0].Exhausted {
		t.Fatalf("initial attempts = %+v", attempts)
	}
}

func requireDueProcessed(t *testing.T, s *testServer, mc *mutableClock, at time.Time, requestID string, want int) {
	t.Helper()
	res, err := processDueAt(t, s, mc, at, requestID)
	if err != nil || res.Processed != want {
		t.Fatalf("%s ProcessDueChecks = %+v/%v, want %d", requestID, res, err, want)
	}
}

func assertAttemptAt(t *testing.T, s *testServer, reference string, index, attempt int,
	outcome string, exhausted bool) CheckAttempt {
	t.Helper()
	attempts := listProviderAttempts(t, s, reference, civil)
	if len(attempts) <= index {
		t.Fatalf("attempt count = %d, want index %d: %+v", len(attempts), index, attempts)
	}
	got := attempts[index]
	if got.Cycle != 1 || got.Attempt != attempt || got.Outcome != outcome || got.Exhausted != exhausted {
		t.Fatalf("attempt[%d] = %+v, want cycle=1 attempt=%d outcome=%s exhausted=%v",
			index, got, attempt, outcome, exhausted)
	}
	return got
}

func assertAttemptDeadline(t *testing.T, attempt CheckAttempt, want time.Time) {
	t.Helper()
	if attempt.Deadline == nil || !attempt.Deadline.Equal(want) {
		t.Fatalf("attempt %d/%d deadline = %v, want %v", attempt.Cycle, attempt.Attempt, attempt.Deadline, want)
	}
}

func driveImmediateOutage(t *testing.T, s *testServer, mc *mutableClock, reference, wantOutcome string) {
	t.Helper()
	t0 := fixedInstant
	first := assertAttemptAt(t, s, reference, 0, 1, wantOutcome, false)
	if first.Deadline != nil {
		t.Fatalf("first failure attempt = %+v", first)
	}
	assertAttemptRetry(t, first, t0.Add(testRetryDelay1))
	requireDueProcessed(t, s, mc, t0.Add(testRetryDelay1-time.Second), "due-before-retry", 0)
	requireDueProcessed(t, s, mc, t0.Add(testRetryDelay1), "due-retry-1", 1)
	second := assertAttemptAt(t, s, reference, 1, 2, wantOutcome, false)
	failure1 := t0.Add(testRetryDelay1)
	assertAttemptRetry(t, second, failure1.Add(testRetryDelay2))
	requireDueProcessed(t, s, mc, failure1.Add(testRetryDelay2), "due-retry-2", 1)
	third := assertAttemptAt(t, s, reference, 2, 3, wantOutcome, true)
	assertNoRetry(t, third)
}

func driveTimeoutOutage(t *testing.T, s *testServer, mc *mutableClock, reference string) {
	t.Helper()
	t0 := fixedInstant
	first := assertAttemptAt(t, s, reference, 0, 1, CheckOutcomePending, false)
	assertAttemptDeadline(t, first, t0.Add(testCheckTimeout))
	requireDueProcessed(t, s, mc, t0.Add(testCheckTimeout-time.Nanosecond), "due-before-timeout", 0)
	requireDueProcessed(t, s, mc, t0.Add(testCheckTimeout), "due-timeout-1", 1)
	failure1 := t0.Add(testCheckTimeout)
	a1 := assertAttemptAt(t, s, reference, 0, 1, CheckOutcomeTimeout, false)
	assertAttemptRetry(t, a1, failure1.Add(testRetryDelay1))
	requireDueProcessed(t, s, mc, failure1.Add(testRetryDelay1), "due-retry-1", 1)
	secondDeadline := failure1.Add(testRetryDelay1).Add(testCheckTimeout)
	a2 := assertAttemptAt(t, s, reference, 1, 2, CheckOutcomePending, false)
	assertAttemptDeadline(t, a2, secondDeadline)
	requireDueProcessed(t, s, mc, secondDeadline, "due-timeout-2", 1)
	a2 = assertAttemptAt(t, s, reference, 1, 2, CheckOutcomeTimeout, false)
	failure2 := secondDeadline
	assertAttemptRetry(t, a2, failure2.Add(testRetryDelay2))
	requireDueProcessed(t, s, mc, failure2.Add(testRetryDelay2), "due-retry-2", 1)
	thirdDeadline := failure2.Add(testRetryDelay2).Add(testCheckTimeout)
	a3 := assertAttemptAt(t, s, reference, 2, 3, CheckOutcomePending, false)
	assertAttemptDeadline(t, a3, thirdDeadline)
	requireDueProcessed(t, s, mc, thirdDeadline, "due-timeout-3", 1)
	a3 = assertAttemptAt(t, s, reference, 2, 3, CheckOutcomeTimeout, true)
	assertNoRetry(t, a3)
}

func assertOutageExhausted(t *testing.T, s *testServer, mc *mutableClock, reference string) {
	t.Helper()
	last := assertAttemptAt(t, s, reference, 2, 3,
		lastAttemptOutcome(t, s, reference), true)
	assertNoRetry(t, last)
	app := readRegistration(t, s, reference)
	if app.State != StateHeld || !hasHold(app, "civil_verification_exhausted") || hasHold(app, "civil_verification_pending") {
		t.Fatalf("exhausted state=%s holds=%v", app.State, app.Holds)
	}
	requireDueProcessed(t, s, mc, mc.Now().Add(24*time.Hour), "due-after-exhaustion", 0)
	if len(listProviderAttempts(t, s, reference, civil)) != 3 {
		t.Fatal("unbounded retry created a fourth attempt")
	}
}

func lastAttemptOutcome(t *testing.T, s *testServer, reference string) string {
	t.Helper()
	attempts := listProviderAttempts(t, s, reference, civil)
	if len(attempts) == 0 {
		t.Fatal("no attempts recorded")
	}
	return attempts[len(attempts)-1].Outcome
}

func assertCycleAuthorisationGuards(t *testing.T, s *testServer, reference string) {
	t.Helper()
	revision := 1
	reason := "provider restored after outage"
	if _, err := s.svc.StartCheckCycle(t.Context(), ownerPrincipal, "cycle-unauthorised", reference,
		NewCheckCycleRequest{Revision: &revision, Provider: civil, Reason: &reason}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("unauthorised cycle error = %v", err)
	}
	blank := "  "
	if _, err := s.svc.StartCheckCycle(t.Context(), checkerAPrincipal, "cycle-blank", reference,
		NewCheckCycleRequest{Revision: &revision, Provider: civil, Reason: &blank}); err == nil {
		t.Fatal("blank new-cycle reason unexpectedly accepted")
	}
	staleRevision := 99
	if _, err := s.svc.StartCheckCycle(t.Context(), checkerAPrincipal, "cycle-stale", reference,
		NewCheckCycleRequest{Revision: &staleRevision, Provider: civil, Reason: &reason}); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale revision cycle error = %v", err)
	}
	if _, err := s.svc.StartCheckCycle(t.Context(), checkerAPrincipal, "cycle-unknown-provider", reference,
		NewCheckCycleRequest{Revision: &revision, Provider: "unknown", Reason: &reason}); err == nil {
		t.Fatal("unknown provider cycle unexpectedly accepted")
	}
	if _, err := s.svc.StartCheckCycle(t.Context(), checkerAPrincipal, "cycle-not-exhausted", reference,
		NewCheckCycleRequest{Revision: &revision, Provider: bank, Reason: &reason}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("non-exhausted cycle error = %v", err)
	}
	if len(listProviderAttempts(t, s, reference, civil)) != 3 {
		t.Fatal("rejected new-cycle requests mutated attempts")
	}
}

func assertOutageRecovery(t *testing.T, s *testServer, reference string, original simulation) {
	t.Helper()
	revision := 1
	reason := "provider restored after outage"
	s.svc.simulations[civil] = original
	restored, err := s.svc.StartCheckCycle(t.Context(), checkerAPrincipal, "cycle-authorised", reference,
		NewCheckCycleRequest{Revision: &revision, Provider: civil, Reason: &reason})
	if err != nil {
		t.Fatalf("authorised new cycle: %v", err)
	}
	if restored.State != StateSubmitted || len(restored.Holds) != 0 {
		t.Fatalf("recovered state=%s holds=%v", restored.State, restored.Holds)
	}
	attempts := listProviderAttempts(t, s, reference, civil)
	if len(attempts) != 4 {
		t.Fatalf("attempts after new cycle = %+v", attempts)
	}
	recovered := attempts[3]
	if recovered.Cycle != 2 || recovered.Attempt != 1 || recovered.Outcome != CheckOutcomePassed || recovered.Exhausted {
		t.Fatalf("recovered attempt = %+v", recovered)
	}
	assertNoRetry(t, recovered)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2
		 AND reason = $3 AND actor = 'principal-checker-a' AND purpose = 'civil'`,
		reference, ActionCheckCycleAuthorised, reason); got != 1 {
		t.Fatalf("authorised cycle history rows = %d, want 1", got)
	}
	if _, err := s.svc.StartCheckCycle(t.Context(), checkerAPrincipal, "cycle-submitted", reference,
		NewCheckCycleRequest{Revision: &revision, Provider: civil, Reason: &reason}); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("new cycle on submitted application error = %v", err)
	}
}

func TestR11cStaleResultDoesNotClearNewerCheckOrDuplicateHold(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	_ = useMutableClock(t, s)
	submitExistingCandidate(t, s)
	s.svc.simulations[civil] = simulation{fault: "pending"}
	reference, oldAttempt := submitPendingDuplicate(t, s)
	newAttempt := returnCorrectAndResubmit(t, s, reference)
	assertStaleResultRejected(t, s, reference, oldAttempt)
	assertCurrentResultClearsOnlyCheck(t, s, reference, newAttempt)
	assertUnknownAttemptRejected(t, s, reference)
}

func submitExistingCandidate(t *testing.T, s *testServer) {
	t.Helper()
	existingDraft := createDraft(t, s, tokenOwner, "individual", purposeFull, individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenOwner, existingDraft.Reference, 1, ""), http.StatusOK)
	if existing := decodeApp(t, s.request(t, tokenOwner, http.MethodGet, "/api/v1/registrations/"+existingDraft.Reference, "", "")); existing.State != StateSubmitted {
		t.Fatalf("existing application state = %s", existing.State)
	}
}

func submitPendingDuplicate(t *testing.T, s *testServer) (string, CheckAttempt) {
	t.Helper()
	draft := createDraft(t, s, tokenOwner, "individual", purposeFull, individualWith("000000002", "Ada", "Lovelace"))
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	held := decodeApp(t, rec)
	if held.State != StateHeld || !hasHold(held, HoldPossibleMatch) || !hasHold(held, "civil_verification_pending") {
		t.Fatalf("held duplicate state=%s holds=%v", held.State, held.Holds)
	}
	oldAttempts := listProviderAttempts(t, s, draft.Reference, civil)
	if len(oldAttempts) != 1 || oldAttempts[0].Revision != 1 || oldAttempts[0].Outcome != CheckOutcomePending {
		t.Fatalf("old attempt = %+v", oldAttempts)
	}
	return draft.Reference, oldAttempts[0]
}

func returnCorrectAndResubmit(t *testing.T, s *testServer, reference string) CheckAttempt {
	t.Helper()
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(reference),
		actionBody(t, 1, "correct contact"), ""), http.StatusOK)
	corrected := individualWith("000000002", "Ada", "Lovelace")
	corrected["contact"] = map[string]any{"email": "ada.corrected@example.test", "phone": "+12345678"}
	rec := s.request(t, tokenOwner, http.MethodPost, revisePath(reference),
		mustJSON(t, map[string]any{"revision": 1, "reason": "correct contact", "profile": corrected}), "")
	assertStatus(t, rec, http.StatusOK)
	revised := decodeApp(t, rec)
	if revised.State != StateDraft || revised.Revision != 2 {
		t.Fatalf("revised application = %+v", revised)
	}
	rec = submitDraft(t, s, tokenOwner, reference, 2, "")
	assertStatus(t, rec, http.StatusOK)
	resent := decodeApp(t, rec)
	if resent.State != StateHeld || !hasHold(resent, HoldPossibleMatch) || !hasHold(resent, "civil_verification_pending") {
		t.Fatalf("resubmitted duplicate state=%s holds=%v", resent.State, resent.Holds)
	}
	currentAttempts := listProviderAttempts(t, s, reference, civil)
	if len(currentAttempts) != 2 {
		t.Fatalf("attempts after correction = %+v", currentAttempts)
	}
	newAttempt := currentAttempts[1]
	if newAttempt.Revision != 2 || newAttempt.Cycle != 1 || newAttempt.Attempt != 1 || newAttempt.Outcome != CheckOutcomePending {
		t.Fatalf("new current attempt = %+v", newAttempt)
	}
	return newAttempt
}

func assertStaleResultRejected(t *testing.T, s *testServer, reference string, oldAttempt CheckAttempt) {
	t.Helper()
	_, applied, err := s.svc.DeliverCheckResult(t.Context(), servicePrincipal, "stale-success", CheckResultDelivery{
		Application: reference, Revision: 1, Provider: civil, Cycle: oldAttempt.Cycle,
		Attempt: oldAttempt.Attempt, Outcome: CheckOutcomePassed, EvidenceToken: "PROOF12345",
	})
	if !errors.Is(err, ErrStaleCheckResult) || applied {
		t.Fatalf("stale old success = applied %v err %v", applied, err)
	}
	_, applied, err = s.svc.DeliverCheckResult(t.Context(), servicePrincipal, "stale-zero-revision", CheckResultDelivery{
		Application: reference, Revision: 0, Provider: civil, Cycle: oldAttempt.Cycle,
		Attempt: oldAttempt.Attempt, Outcome: CheckOutcomePassed,
	})
	if !errors.Is(err, ErrStaleCheckResult) || applied {
		t.Fatalf("zero revision result = applied %v err %v", applied, err)
	}
	stillHeld := readRegistration(t, s, reference)
	if stillHeld.State != StateHeld || !hasHold(stillHeld, HoldPossibleMatch) || !hasHold(stillHeld, "civil_verification_pending") {
		t.Fatalf("after stale result state=%s holds=%v", stillHeld.State, stillHeld.Holds)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM review_candidate WHERE application = $1 AND revision = 2 AND resolution = 'open'`,
		reference); got != 1 {
		t.Fatalf("open duplicate candidates after stale result = %d, want 1", got)
	}
	afterStale := listProviderAttempts(t, s, reference, civil)
	if afterStale[0].Outcome != CheckOutcomePending || afterStale[1].Outcome != CheckOutcomePending {
		t.Fatalf("stale result mutated attempts = %+v", afterStale)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2 AND target_revision = 1`,
		reference, ActionCheckResultIgnored); got != 1 {
		t.Fatalf("stale result audit rows = %d, want 1", got)
	}
}

func assertCurrentResultClearsOnlyCheck(t *testing.T, s *testServer, reference string, newAttempt CheckAttempt) {
	t.Helper()
	updated, applied, err := s.svc.DeliverCheckResult(t.Context(), servicePrincipal, "current-success", CheckResultDelivery{
		Application: reference, Revision: 2, Provider: civil, Cycle: newAttempt.Cycle,
		Attempt: newAttempt.Attempt, Outcome: CheckOutcomePassed, EvidenceToken: "PROOF12345",
	})
	if err != nil || !applied || updated.Outcome != CheckOutcomePassed {
		t.Fatalf("current success = %+v applied=%v err=%v", updated, applied, err)
	}
	afterCurrent := readRegistration(t, s, reference)
	if afterCurrent.State != StateHeld || !hasHold(afterCurrent, HoldPossibleMatch) || hasHold(afterCurrent, "civil_verification_pending") {
		t.Fatalf("after current success state=%s holds=%v", afterCurrent.State, afterCurrent.Holds)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM review_candidate WHERE application = $1 AND revision = 2 AND resolution = 'open'`,
		reference); got != 1 {
		t.Fatalf("open duplicate candidates after current success = %d, want 1", got)
	}
	finalRows := listProviderAttempts(t, s, reference, civil)
	if finalRows[0].Outcome != CheckOutcomePending || finalRows[1].Outcome != CheckOutcomePassed {
		t.Fatalf("attempt rows after current success = %+v", finalRows)
	}
}

func assertUnknownAttemptRejected(t *testing.T, s *testServer, reference string) {
	t.Helper()
	_, applied, err := s.svc.DeliverCheckResult(t.Context(), servicePrincipal, "unknown-attempt", CheckResultDelivery{
		Application: reference, Revision: 2, Provider: civil, Cycle: 9, Attempt: 9,
		Outcome: CheckOutcomePassed, EvidenceToken: "PROOF12345",
	})
	if !errors.Is(err, ErrStaleCheckResult) || applied {
		t.Fatalf("unknown attempt result = applied %v err %v", applied, err)
	}
	if rows := listProviderAttempts(t, s, reference, civil); len(rows) != 2 || rows[1].Outcome != CheckOutcomePassed {
		t.Fatalf("unknown attempt delivery mutated rows = %+v", rows)
	}
}

func TestR11cStaleAttemptResultCannotClearNewerAttempt(t *testing.T) {
	t.Parallel()
	s, draft := startStaleAttemptScenario(t)
	verifyOlderAttemptRejected(t, s, draft, 1)
	verifyCurrentAttemptClearsHold(t, s, draft, 2)
}

func startStaleAttemptScenario(t *testing.T) (*testServer, party.Draft) {
	t.Helper()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	s.svc.simulations[civil] = simulation{fault: "unavailable"}
	draft := createDraft(t, s, tokenOwner, "individual", purposeFull, individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	first := listProviderAttempts(t, s, draft.Reference, civil)[0]
	if first.Attempt != 1 || first.Outcome != CheckOutcomeUnavailable {
		t.Fatalf("first attempt = %+v", first)
	}
	mc.Set(fixedInstant.Add(60 * time.Second))
	s.svc.simulations[civil] = simulation{fault: "pending"}
	res, err := s.svc.ProcessDueChecks(t.Context(), servicePrincipal, "due-retry")
	if err != nil || res.Processed != 1 {
		t.Fatalf("retry ProcessDueChecks = %+v/%v", res, err)
	}
	attempts := listProviderAttempts(t, s, draft.Reference, civil)
	if len(attempts) != 2 || attempts[1].Outcome != CheckOutcomePending {
		t.Fatalf("newer attempt rows = %+v", attempts)
	}
	return s, draft
}

func verifyOlderAttemptRejected(t *testing.T, s *testServer, draft party.Draft, attempt int) {
	t.Helper()
	_, applied, err := s.svc.DeliverCheckResult(t.Context(), servicePrincipal, "old-attempt", CheckResultDelivery{
		Application: draft.Reference, Revision: 1, Provider: civil, Cycle: 1, Attempt: attempt,
		Outcome: CheckOutcomePassed, EvidenceToken: "PROOF12345",
	})
	if !errors.Is(err, ErrStaleCheckResult) || applied {
		t.Fatalf("old attempt result = applied %v err %v", applied, err)
	}
	app := readRegistration(t, s, draft.Reference)
	if app.State != StateHeld || !hasHold(app, "civil_verification_pending") {
		t.Fatalf("after old attempt state=%s holds=%v", app.State, app.Holds)
	}
	unchanged := listProviderAttempts(t, s, draft.Reference, civil)
	if unchanged[0].Outcome != CheckOutcomeUnavailable || unchanged[1].Outcome != CheckOutcomePending {
		t.Fatalf("old attempt mutated newer state = %+v", unchanged)
	}
}

func verifyCurrentAttemptClearsHold(t *testing.T, s *testServer, draft party.Draft, attempt int) {
	t.Helper()
	updated, applied, err := s.svc.DeliverCheckResult(t.Context(), servicePrincipal, "current-attempt", CheckResultDelivery{
		Application: draft.Reference, Revision: 1, Provider: civil, Cycle: 1, Attempt: attempt,
		Outcome: CheckOutcomePassed, EvidenceToken: "PROOF12345",
	})
	if err != nil || !applied || updated.Outcome != CheckOutcomePassed {
		t.Fatalf("current attempt result = %+v applied=%v err=%v", updated, applied, err)
	}
	done := readRegistration(t, s, draft.Reference)
	if done.State != StateSubmitted || len(done.Holds) != 0 {
		t.Fatalf("after current attempt state=%s holds=%v", done.State, done.Holds)
	}
}

func TestR11cPendingResultDeliveryIsIdempotent(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	_ = useMutableClock(t, s)
	s.svc.simulations[civil] = simulation{fault: "pending"}
	draft := createDraft(t, s, tokenOwner, "individual", purposeFull, individualWith("000000001", "Ada", "Lovelace"))
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	attempt := listProviderAttempts(t, s, draft.Reference, civil)[0]
	if attempt.Outcome != CheckOutcomePending || attempt.Deadline == nil {
		t.Fatalf("pending attempt = %+v", attempt)
	}
	revision := 1
	reason := "not exhausted yet"
	if _, err := s.svc.StartCheckCycle(t.Context(), checkerAPrincipal, "cycle-not-exhausted-any", draft.Reference,
		NewCheckCycleRequest{Revision: &revision, Reason: &reason}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("omitted-provider cycle before exhaustion error = %v", err)
	}
	delivery := CheckResultDelivery{
		Application: draft.Reference, Revision: 1, Provider: civil, Cycle: 1, Attempt: 1,
		Outcome: CheckOutcomePassed, EvidenceToken: "PROOF12345",
	}
	first, applied, err := s.svc.DeliverCheckResult(t.Context(), servicePrincipal, "deliver-1", delivery)
	if err != nil || !applied || first.Outcome != CheckOutcomePassed || first.ResolvedAt == nil {
		t.Fatalf("first delivery = %+v applied=%v err=%v", first, applied, err)
	}
	second, applied, err := s.svc.DeliverCheckResult(t.Context(), servicePrincipal, "deliver-2", delivery)
	if err != nil || applied || second.Outcome != CheckOutcomePassed {
		t.Fatalf("repeated delivery = %+v applied=%v err=%v", second, applied, err)
	}
	late, applied, err := s.svc.DeliverCheckResult(t.Context(), servicePrincipal, "deliver-late", CheckResultDelivery{
		Application: draft.Reference, Revision: 1, Provider: civil, Cycle: 1, Attempt: 1,
		Outcome: CheckOutcomeFailed,
	})
	if !errors.Is(err, ErrStaleCheckResult) || applied {
		t.Fatalf("late conflicting delivery = %+v applied=%v err=%v", late, applied, err)
	}
	app := readRegistration(t, s, draft.Reference)
	if app.State != StateSubmitted || len(app.Holds) != 0 {
		t.Fatalf("after idempotent delivery state=%s holds=%v", app.State, app.Holds)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2 AND purpose = 'civil' AND outcome = 'passed'`,
		draft.Reference, verificationAction); got != 1 {
		t.Fatalf("passed outcome history rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2 AND outcome = 'duplicate'`,
		draft.Reference, ActionCheckResultIgnored); got != 1 {
		t.Fatalf("duplicate ignored audit rows = %d, want 1", got)
	}
	if _, _, err := s.svc.DeliverCheckResult(t.Context(), ownerPrincipal, "deliver-unauthorised", delivery); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("unauthorised delivery error = %v", err)
	}
	if _, _, err := s.svc.DeliverCheckResult(t.Context(), servicePrincipal, "deliver-missing", CheckResultDelivery{
		Application: "missing-application", Revision: 1, Provider: civil, Cycle: 1, Attempt: 1, Outcome: CheckOutcomePassed,
	}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing application delivery error = %v", err)
	}
}

func TestR11cMalformedDeliveryBecomesBoundedFailure(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	_ = useMutableClock(t, s)
	s.svc.simulations[civil] = simulation{fault: "pending"}
	draft := createDraft(t, s, tokenOwner, "individual", purposeFull, individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	updated, applied, err := s.svc.DeliverCheckResult(t.Context(), servicePrincipal, "malformed-delivery", CheckResultDelivery{
		Application: draft.Reference, Revision: 1, Provider: civil, Cycle: 1, Attempt: 1,
		Outcome: "not-a-valid-reply",
	})
	if err != nil || !applied || updated.Outcome != CheckOutcomeMalformed {
		t.Fatalf("malformed delivery = %+v applied=%v err=%v", updated, applied, err)
	}
	if updated.Exhausted {
		t.Fatalf("first malformed failure exhausted too early: %+v", updated)
	}
	assertAttemptRetry(t, updated, fixedInstant.Add(60*time.Second))
	app := readRegistration(t, s, draft.Reference)
	if app.State != StateHeld || !hasHold(app, "civil_verification_pending") {
		t.Fatalf("malformed delivery state=%s holds=%v", app.State, app.Holds)
	}
	if got := scalarInt(t, s.store, `SELECT revision FROM party_application_version WHERE application = $1`, draft.Reference); got != 1 {
		t.Fatalf("profile version rows after malformed reply = %d, want 1", got)
	}
	_, applied, err = s.svc.DeliverCheckResult(t.Context(), servicePrincipal, "malformed-overwrite", CheckResultDelivery{
		Application: draft.Reference, Revision: 1, Provider: civil, Cycle: 1, Attempt: 1,
		Outcome: CheckOutcomePassed, EvidenceToken: "PROOF12345",
	})
	if !errors.Is(err, ErrStaleCheckResult) || applied {
		t.Fatalf("result after malformed = applied %v err %v", applied, err)
	}
}

func TestR11cIndependentHoldsAndConcurrentResultDelivery(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	_ = useMutableClock(t, s)
	s.svc.simulations[civil] = simulation{fault: "pending"}
	s.svc.simulations[bank] = simulation{fault: "pending"}
	draft := createDraft(t, s, tokenOwner, "individual", purposeFull, individualWith("000000001", "Ada", "Lovelace"))
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	assertTwoPendingChecks(t, s, draft.Reference)
	clearCivilHold(t, s, draft.Reference)
	appliedCount := deliverBankConcurrently(t, s, draft.Reference)
	if appliedCount != 1 {
		t.Fatalf("concurrent delivery applied %d times, want 1", appliedCount)
	}
	assertConcurrentDeliverySettled(t, s, draft.Reference)
}

func assertTwoPendingChecks(t *testing.T, s *testServer, reference string) {
	t.Helper()
	app := readRegistration(t, s, reference)
	if app.State != StateHeld || !hasHold(app, "civil_verification_pending") || !hasHold(app, "bank_verification_pending") {
		t.Fatalf("two pending checks state=%s holds=%v", app.State, app.Holds)
	}
}

func clearCivilHold(t *testing.T, s *testServer, reference string) {
	t.Helper()
	_, applied, err := s.svc.DeliverCheckResult(t.Context(), servicePrincipal, "civil-ok", CheckResultDelivery{
		Application: reference, Revision: 1, Provider: civil, Cycle: 1, Attempt: 1,
		Outcome: CheckOutcomePassed, EvidenceToken: "PROOF12345",
	})
	if err != nil || !applied {
		t.Fatalf("civil delivery = applied %v err %v", applied, err)
	}
	app := readRegistration(t, s, reference)
	if app.State != StateHeld || hasHold(app, "civil_verification_pending") || !hasHold(app, "bank_verification_pending") {
		t.Fatalf("after civil clear state=%s holds=%v", app.State, app.Holds)
	}
}

func deliverBankConcurrently(t *testing.T, s *testServer, reference string) int {
	t.Helper()
	const workers = 8
	var wg sync.WaitGroup
	appliedResults := make([]bool, workers)
	errResults := make([]error, workers)
	for i := range workers {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			_, wasApplied, deliveryErr := s.svc.DeliverCheckResult(t.Context(), servicePrincipal,
				fmt.Sprintf("bank-concurrent-%d", index), CheckResultDelivery{
					Application: reference, Revision: 1, Provider: bank, Cycle: 1, Attempt: 1,
					Outcome: CheckOutcomePassed,
				})
			appliedResults[index] = wasApplied
			errResults[index] = deliveryErr
		}(i)
	}
	wg.Wait()
	appliedCount := 0
	for i := range workers {
		if errResults[i] != nil {
			t.Fatalf("concurrent delivery %d error = %v", i, errResults[i])
		}
		if appliedResults[i] {
			appliedCount++
		}
	}
	return appliedCount
}

func assertConcurrentDeliverySettled(t *testing.T, s *testServer, reference string) {
	t.Helper()
	app := readRegistration(t, s, reference)
	if app.State != StateSubmitted || len(app.Holds) != 0 {
		t.Fatalf("after concurrent delivery state=%s holds=%v", app.State, app.Holds)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_submitted'
		 AND previous_state = 'held' AND next_state = 'submitted'`,
		reference); got != 1 {
		t.Fatalf("held-to-submitted transitions = %d, want 1", got)
	}
	bankAttempts := listProviderAttempts(t, s, reference, bank)
	if len(bankAttempts) != 1 || bankAttempts[0].Outcome != CheckOutcomePassed {
		t.Fatalf("bank attempts after concurrent delivery = %+v", bankAttempts)
	}
}

func TestR11cAuthorisedNewCyclePreservesUnrelatedDuplicateHold(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	existingDraft := createDraft(t, s, tokenOwner, "individual", purposeFull, individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenOwner, existingDraft.Reference, 1, ""), http.StatusOK)
	originalCivil := s.svc.simulations[civil]
	s.svc.simulations[civil] = simulation{fault: "unavailable"}
	draft := createDraft(t, s, tokenOwner, "individual", purposeFull, individualWith("000000002", "Ada", "Lovelace"))
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	if held := decodeApp(t, rec); held.State != StateHeld || !hasHold(held, HoldPossibleMatch) || !hasHold(held, "civil_verification_pending") {
		t.Fatalf("held state=%s holds=%v", held.State, held.Holds)
	}
	mc.Set(fixedInstant.Add(60 * time.Second))
	if _, err := s.svc.ProcessDueChecks(t.Context(), servicePrincipal, "due-1"); err != nil {
		t.Fatalf("retry 1: %v", err)
	}
	mc.Set(fixedInstant.Add(60*time.Second + 300*time.Second))
	if _, err := s.svc.ProcessDueChecks(t.Context(), servicePrincipal, "due-2"); err != nil {
		t.Fatalf("retry 2: %v", err)
	}
	exhausted := readRegistration(t, s, draft.Reference)
	if exhausted.State != StateHeld || !hasHold(exhausted, HoldPossibleMatch) || !hasHold(exhausted, "civil_verification_exhausted") {
		t.Fatalf("exhausted holds=%v", exhausted.Holds)
	}
	bankBefore := listProviderAttempts(t, s, draft.Reference, bank)
	s.svc.simulations[civil] = originalCivil
	revision := 1
	reason := "provider restored, restart civil check"
	recovered, err := s.svc.StartCheckCycle(t.Context(), checkerAPrincipal, "cycle-duplicate", draft.Reference,
		NewCheckCycleRequest{Revision: &revision, Reason: &reason})
	if err != nil {
		t.Fatalf("new cycle: %v", err)
	}
	if recovered.State != StateHeld || !hasHold(recovered, HoldPossibleMatch) || hasHold(recovered, "civil_verification_exhausted") {
		t.Fatalf("recovered with duplicate state=%s holds=%v", recovered.State, recovered.Holds)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM review_candidate WHERE application = $1 AND revision = 1 AND resolution = 'open'`,
		draft.Reference); got != 1 {
		t.Fatalf("duplicate candidates after new cycle = %d, want 1", got)
	}
	civilAttempts := listProviderAttempts(t, s, draft.Reference, civil)
	latest := civilAttempts[len(civilAttempts)-1]
	if latest.Cycle != 2 || latest.Attempt != 1 || latest.Outcome != CheckOutcomePassed {
		t.Fatalf("latest civil attempt = %+v", latest)
	}
	bankAfter := listProviderAttempts(t, s, draft.Reference, bank)
	if len(bankBefore) != len(bankAfter) || bankAfter[0].Cycle != 1 || bankAfter[0].Outcome != CheckOutcomePassed {
		t.Fatalf("unrelated bank attempts changed: before=%+v after=%+v", bankBefore, bankAfter)
	}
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

func TestR11cSubmittedApplicationReturnsToHeldOnFailure(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	_ = useMutableClock(t, s)
	s.svc.simulations[civil] = simulation{fault: "pending"}
	draft := createDraft(t, s, tokenOwner, "individual", purposeFull, individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_application SET state = 'submitted', holds = '{}' WHERE reference = $1`, draft.Reference); err != nil {
		t.Fatalf("stage submitted application: %v", err)
	}
	heldTransitions := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_held'
		 AND previous_state = 'submitted' AND next_state = 'held'`, draft.Reference)
	_, applied, err := s.svc.DeliverCheckResult(t.Context(), servicePrincipal, "failure-after-submit", CheckResultDelivery{
		Application: draft.Reference, Revision: 1, Provider: civil, Cycle: 1, Attempt: 1,
		Outcome: CheckOutcomeMalformed,
	})
	if err != nil || !applied {
		t.Fatalf("delivery after submit = applied %v err %v", applied, err)
	}
	app := readRegistration(t, s, draft.Reference)
	if app.State != StateHeld || !hasHold(app, "civil_verification_pending") {
		t.Fatalf("after submitted failure state=%s holds=%v", app.State, app.Holds)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_held'
		 AND previous_state = 'submitted' AND next_state = 'held'`, draft.Reference); got != heldTransitions+1 {
		t.Fatalf("submitted-to-held history rows = %d, want %d", got, heldTransitions+1)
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
	if got := verificationHoldReason(civil, false); got != "civil_verification_pending" {
		t.Fatalf("pending hold reason = %q", got)
	}
	if got := verificationHoldReason(civil, true); got != "civil_verification_exhausted" {
		t.Fatalf("exhausted hold reason = %q", got)
	}
}

func TestR11cDueCheckAuthorization(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	_ = useMutableClock(t, s)
	if _, err := s.svc.ProcessDueChecks(t.Context(), ownerPrincipal, "due-unauthorised"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("unauthorised due processing error = %v", err)
	}
	if _, err := s.svc.ProcessDueChecks(t.Context(), servicePrincipal, "due-empty"); err != nil {
		t.Fatalf("empty due processing error = %v", err)
	}
}
