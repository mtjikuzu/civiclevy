package registration

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestSubmitCompleteUniqueAndUncertainDraftsAndScopedResolution(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)

	first := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	r6aAssertUniqueSubmission(t, s, first.Reference)

	uncertain := createDraft(t, s, tokenOther, "individual", "full", individualWith("000000002", "Ada", "Lovelace"))
	r6aAssertUncertainSubmission(t, s, uncertain.Reference)
	r6aAssertReviewQueueAndAccess(t, s, first.Reference, uncertain.Reference)
	r6aAssertScopedResolution(t, s, uncertain.Reference)
}

func r6aAssertUniqueSubmission(t *testing.T, s *testServer, reference string) {
	t.Helper()
	firstSubmit := submitDraft(t, s, tokenOwner, reference, 1, "")
	assertStatus(t, firstSubmit, http.StatusOK)
	firstApp := decodeApp(t, firstSubmit)
	if firstApp.State != StateSubmitted || len(firstApp.Holds) != 0 || firstApp.PackVersion != "EXAMPLE-1" {
		t.Fatalf("first submitted app = %+v", firstApp)
	}
	if firstApp.SubmittedAt == nil || !firstApp.SubmittedAt.Equal(fixedInstant) {
		t.Fatalf("submitted_at = %v, want %v", firstApp.SubmittedAt, fixedInstant)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, reference); got != StateSubmitted {
		t.Fatalf("stored first state = %q, want submitted", got)
	}
	if got := scalarString(t, s.store, `SELECT pack_version FROM party_application WHERE reference = $1`, reference); got != "EXAMPLE-1" {
		t.Fatalf("stored first pack edition = %q", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM registration_decision WHERE target = $1 AND action = 'submitted' AND pack_version = 'EXAMPLE-1' AND actor = 'principal-owner' AND office = 'A' AND recorded_at = $2`,
		reference, fixedInstant); got != 1 {
		t.Fatalf("first submitted decision rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_submitted' AND previous_state = 'draft' AND next_state = 'submitted' AND channel = 'self_service'`,
		reference); got != 1 {
		t.Fatalf("first submit history rows = %d, want 1", got)
	}
}

func r6aAssertUncertainSubmission(t *testing.T, s *testServer, reference string) {
	t.Helper()
	uncertainSubmit := submitDraft(t, s, tokenOther, reference, 1, "")
	assertStatus(t, uncertainSubmit, http.StatusOK)
	heldApp := decodeApp(t, uncertainSubmit)
	if heldApp.State != StateHeld || len(heldApp.Holds) != 1 || heldApp.Holds[0] != HoldPossibleMatch {
		t.Fatalf("uncertain submitted app = %+v", heldApp)
	}
	if len(heldApp.Candidates) != 0 {
		t.Fatalf("applicant response exposed candidates: %+v", heldApp.Candidates)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, reference); got != StateHeld {
		t.Fatalf("stored uncertain state = %q, want held", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_application WHERE reference = $1 AND holds = ARRAY['possible_match']`, reference); got != 1 {
		t.Fatalf("stored holds rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_held' AND previous_state = 'submitted' AND next_state = 'held' AND reason = 'possible_match'`,
		reference); got != 1 {
		t.Fatalf("held history rows = %d, want 1", got)
	}
}

func r6aAssertReviewQueueAndAccess(t *testing.T, s *testServer, firstRef, uncertainRef string) {
	t.Helper()
	queueRec := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/review-queue", "", "")
	assertStatus(t, queueRec, http.StatusOK)
	queue := decodeQueue(t, queueRec)
	if len(queue) != 2 {
		t.Fatalf("review queue = %+v, want two applications", queue)
	}
	states := map[string]string{}
	for _, item := range queue {
		states[item.Reference] = item.State
	}
	if states[firstRef] != StateSubmitted || states[uncertainRef] != StateHeld {
		t.Fatalf("review queue states = %+v", states)
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, "/api/v1/registrations/review-queue", "", ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodGet, "/api/v1/registrations/review-queue", "", ""), http.StatusForbidden)
}

func r6aAssertScopedResolution(t *testing.T, s *testServer, uncertainRef string) {
	t.Helper()
	staffViewRec := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/"+uncertainRef, "", "")
	assertStatus(t, staffViewRec, http.StatusOK)
	staffView := decodeApp(t, staffViewRec)
	if len(staffView.Candidates) != 1 || staffView.Candidates[0].Criterion != "name_equal" ||
		staffView.Candidates[0].Resolution != "open" {
		t.Fatalf("staff candidate view = %+v", staffView.Candidates)
	}
	candidateRef := staffView.Candidates[0].CandidateReference
	resolvePath := "/api/v1/registrations/" + uncertainRef + "/candidates/" + candidateRef + "/resolve"
	resolveBody := mustJSON(t, map[string]any{
		"revision": 1, "resolution": "distinct", "reason": "birth date and evidence confirm different person",
	})

	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, resolvePath, resolveBody, ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, resolvePath, resolveBody, ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenCheckerB, http.MethodPost, resolvePath, resolveBody, ""), http.StatusNotFound)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM review_candidate WHERE application = $1 AND revision = 1 AND resolution = 'open'`,
		uncertainRef); got != 1 {
		t.Fatalf("candidate resolution changed by refused calls: open rows = %d", got)
	}

	resolvedRec := s.request(t, tokenCheckerA, http.MethodPost, resolvePath, resolveBody, "")
	assertStatus(t, resolvedRec, http.StatusOK)
	resolvedApp := decodeApp(t, resolvedRec)
	if resolvedApp.State != StateSubmitted || len(resolvedApp.Holds) != 0 {
		t.Fatalf("resolved app = %+v", resolvedApp)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, uncertainRef); got != StateSubmitted {
		t.Fatalf("stored state after resolution = %q, want submitted", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM review_candidate WHERE application = $1 AND revision = 1 AND resolution = 'distinct' AND reviewer = 'principal-checker-a' AND resolution_reason = 'birth date and evidence confirm different person' AND resolved_at = $2`,
		uncertainRef, fixedInstant); got != 1 {
		t.Fatalf("fresh resolved candidate rows = %d, want 1", got)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM identity_record WHERE application = $1 AND revision = 1`, uncertainRef); got != duplicateStatePending {
		t.Fatalf("identity reservation state after dismissal = %q, want pending", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'review_candidate_resolved' AND reason = 'birth date and evidence confirm different person'`,
		uncertainRef); got != 1 {
		t.Fatalf("resolution history rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_submitted' AND previous_state = 'held' AND next_state = 'submitted'`,
		uncertainRef); got != 1 {
		t.Fatalf("held-to-submitted history rows = %d, want 1", got)
	}
}

const duplicateStatePending = "pending"

func TestWithdrawHeldReleasesReservationAndMissingContactNeverEntersQueue(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	r6aAssertMissingContactNeverQueued(t, newTestServer(t))
	r6aAssertHeldWithdrawalReleases(t, s)
}

func r6aAssertMissingContactNeverQueued(t *testing.T, s *testServer) {
	t.Helper()
	missingContact := validIndividual()
	delete(missingContact, "contact")
	incomplete := createDraft(t, s, tokenOwner, "individual", "full", missingContact)
	incompleteSubmit := submitDraft(t, s, tokenOwner, incomplete.Reference, 1, "")
	assertStatus(t, incompleteSubmit, http.StatusUnprocessableEntity)
	problem := decodeProblem(t, incompleteSubmit)
	if issue, ok := findIssue(problem.Errors, "/profile/contact"); !ok || issue.Reason != "missing" {
		t.Fatalf("incomplete submit errors = %+v, want missing contact", problem.Errors)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, incomplete.Reference); got != StateDraft {
		t.Fatalf("incomplete draft state = %q, want draft", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM identity_record`); got != 0 {
		t.Fatalf("identity reservations after incomplete submit = %d, want 0", got)
	}
	queueRec := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/review-queue", "", "")
	assertStatus(t, queueRec, http.StatusOK)
	if queue := decodeQueue(t, queueRec); len(queue) != 0 {
		t.Fatalf("missing contact entered queue: %+v", queue)
	}
}

func r6aAssertHeldWithdrawalReleases(t *testing.T, s *testServer) {
	t.Helper()
	first := createDraft(t, s, tokenOther, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenOther, first.Reference, 1, ""), http.StatusOK)
	heldDraft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000002", "Ada", "Lovelace"))
	heldRec := submitDraft(t, s, tokenOwner, heldDraft.Reference, 1, "")
	assertStatus(t, heldRec, http.StatusOK)
	if decodeApp(t, heldRec).State != StateHeld {
		t.Fatalf("second app state = %q, want held", decodeApp(t, heldRec).State)
	}
	if got := scalarString(t, s.store, `SELECT state FROM identity_record WHERE application = $1`, heldDraft.Reference); got != duplicateStatePending {
		t.Fatalf("held reservation state = %q, want pending", got)
	}

	withdrawRec := s.request(t, tokenOwner, http.MethodPost, withdrawPath(heldDraft.Reference),
		actionBody(t, 1, "withdrawing uncertain application"), "")
	assertStatus(t, withdrawRec, http.StatusOK)
	withdrawn := decodeApp(t, withdrawRec)
	if withdrawn.State != StateCancelled || len(withdrawn.Holds) != 0 {
		t.Fatalf("withdrawn app = %+v", withdrawn)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, heldDraft.Reference); got != StateCancelled {
		t.Fatalf("stored withdrawn state = %q, want cancelled", got)
	}
	if got := scalarString(t, s.store, `SELECT state FROM identity_record WHERE application = $1`, heldDraft.Reference); got != "released" {
		t.Fatalf("released reservation state = %q, want released", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1`, heldDraft.Reference); got < 4 {
		t.Fatalf("history rows after withdrawal = %d, want at least 4", got)
	}
	getRec := s.request(t, tokenOwner, http.MethodGet, "/api/v1/registrations/"+heldDraft.Reference, "", "")
	assertStatus(t, getRec, http.StatusOK)
	historyApp := decodeApp(t, getRec)
	actions := map[string]bool{}
	for _, entry := range historyApp.History {
		actions[entry.Action] = true
	}
	for _, action := range []string{"draft_created", "application_submitted", "application_held", "application_withdrawn"} {
		if !actions[action] {
			t.Fatalf("withdrawn history missing %q: %+v", action, historyApp.History)
		}
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM registration_decision WHERE target = $1 AND action = 'withdrawn' AND reason = 'withdrawing uncertain application'`,
		heldDraft.Reference); got != 1 {
		t.Fatalf("withdrawn decision rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_withdrawn' AND previous_state = 'held' AND next_state = 'cancelled' AND reason = 'withdrawing uncertain application'`,
		heldDraft.Reference); got != 1 {
		t.Fatalf("withdrawn history rows = %d, want 1", got)
	}
	queueAfter := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/review-queue", "", "")
	assertStatus(t, queueAfter, http.StatusOK)
	if queue := decodeQueue(t, queueAfter); len(queue) != 1 || queue[0].Reference != first.Reference {
		t.Fatalf("queue after withdrawal = %+v, want only first application", queue)
	}
}

func TestResolutionKeepsHeldUntilEveryCandidateIsResolved(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)

	first := createDraft(t, s, tokenThird, "individual", "full", individualWith("000000011", "Katherine", "Johnson"))
	assertStatus(t, submitDraft(t, s, tokenThird, first.Reference, 1, ""), http.StatusOK)
	second := createDraft(t, s, tokenOther, "individual", "full", individualWith("000000012", "Katharine", "Johnson"))
	secondRec := submitDraft(t, s, tokenOther, second.Reference, 1, "")
	assertStatus(t, secondRec, http.StatusOK)
	if decodeApp(t, secondRec).State != StateHeld {
		t.Fatalf("second state = %q, want held", decodeApp(t, secondRec).State)
	}
	third := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000013", "Katherine", "Johnson"))
	thirdRec := submitDraft(t, s, tokenOwner, third.Reference, 1, "")
	assertStatus(t, thirdRec, http.StatusOK)
	if decodeApp(t, thirdRec).State != StateHeld {
		t.Fatalf("third state = %q, want held", decodeApp(t, thirdRec).State)
	}
	staffRec := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/"+third.Reference, "", "")
	assertStatus(t, staffRec, http.StatusOK)
	staff := decodeApp(t, staffRec)
	if len(staff.Candidates) != 2 {
		t.Fatalf("third candidates = %+v, want two", staff.Candidates)
	}
	firstCandidate := staff.Candidates[0].CandidateReference
	secondCandidate := staff.Candidates[1].CandidateReference
	onePath := "/api/v1/registrations/" + third.Reference + "/candidates/" + firstCandidate + "/resolve"
	oneBody := mustJSON(t, map[string]any{"revision": 1, "resolution": "distinct", "reason": "different birth date"})
	oneRec := s.request(t, tokenCheckerA, http.MethodPost, onePath, oneBody, "")
	assertStatus(t, oneRec, http.StatusOK)
	oneApp := decodeApp(t, oneRec)
	if oneApp.State != StateHeld || len(oneApp.Holds) != 1 || oneApp.Holds[0] != HoldPossibleMatch {
		t.Fatalf("state after first dismissal = %+v", oneApp)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, third.Reference); got != StateHeld {
		t.Fatalf("stored state after first dismissal = %q, want held", got)
	}
	twoPath := "/api/v1/registrations/" + third.Reference + "/candidates/" + secondCandidate + "/resolve"
	twoBody := mustJSON(t, map[string]any{"revision": 1, "resolution": "distinct", "reason": "different locality evidence"})
	twoRec := s.request(t, tokenCheckerA, http.MethodPost, twoPath, twoBody, "")
	assertStatus(t, twoRec, http.StatusOK)
	twoApp := decodeApp(t, twoRec)
	if twoApp.State != StateSubmitted || len(twoApp.Holds) != 0 {
		t.Fatalf("state after second dismissal = %+v", twoApp)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, third.Reference); got != StateSubmitted {
		t.Fatalf("stored state after second dismissal = %q, want submitted", got)
	}
}

func TestCheckGateHoldsSubmission(t *testing.T) {
	t.Parallel()
	gateCalls := 0
	s := newTestServerWith(t, WithCheckGate(CheckGateFunc(func(_ context.Context, _ pgx.Tx, req CheckRequest) (CheckResult, error) {
		gateCalls++
		if req.Application == "" || req.Revision != 1 || req.PackVersion != "EXAMPLE-1" {
			t.Errorf("unexpected gate request: %+v", req)
		}
		return CheckResult{Clear: false, Reasons: []string{"civil_verification_pending"}}, nil
	})))
	draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.State != StateHeld || len(app.Holds) != 1 || app.Holds[0] != "civil_verification_pending" {
		t.Fatalf("gated app = %+v", app)
	}
	if gateCalls != 1 {
		t.Fatalf("gate calls = %d, want 1", gateCalls)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_application WHERE reference = $1 AND holds = ARRAY['civil_verification_pending']`,
		draft.Reference); got != 1 {
		t.Fatalf("stored gated holds rows = %d, want 1", got)
	}
}
