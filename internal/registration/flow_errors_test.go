package registration

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
)

func TestSubmitWithdrawReturnRejectErrorAndValidationPaths(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))

	assertSubmitValidationAndScopeErrors(t, s, draft.Reference)
	assertDuplicateSubmissionHeld(t, newTestServer(t))
	assertTamperedSubmissionRejected(t, newTestServer(t))
	assertWithdrawDraftPaths(t, newTestServer(t))
	assertUnsubmittedDecisionConflicts(t, newTestServer(t))
	assertReturnWorkflowAndReturnedWithdrawal(t, newTestServer(t))
	assertRejectWithoutReservationNotFound(t, newTestServer(t))
}

func assertSubmitValidationAndScopeErrors(t *testing.T, s *testServer, reference string) {
	t.Helper()
	missingRev := s.request(t, tokenOwner, http.MethodPost, submitPath(reference), "{}", "")
	assertStatus(t, missingRev, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, missingRev).Errors, "/revision"); !ok || issue.Reason != "missing" {
		t.Fatalf("submit missing revision errors = %+v", decodeProblem(t, missingRev).Errors)
	}
	zeroRev := s.request(t, tokenOwner, http.MethodPost, submitPath(reference), `{"revision":0}`, "")
	assertStatus(t, zeroRev, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, zeroRev).Errors, "/revision"); !ok || issue.Reason != "invalid" {
		t.Fatalf("submit zero revision errors = %+v", decodeProblem(t, zeroRev).Errors)
	}
	assertStatus(t, submitDraft(t, s, tokenOwner, reference, 2, ""), http.StatusConflict)
	assertStatus(t, submitDraft(t, s, tokenOwner, "draft-absent", 1, ""), http.StatusNotFound)
	assertStatus(t, submitDraft(t, s, tokenOther, reference, 1, ""), http.StatusNotFound)
	assertStatus(t, submitDraft(t, s, tokenMakerB, reference, 1, ""), http.StatusNotFound)
	assertStatus(t, submitDraft(t, s, tokenCheckerA, reference, 1, ""), http.StatusForbidden)
	assertStatus(t, submitDraft(t, s, tokenAuditorA, reference, 1, ""), http.StatusForbidden)
}

func assertDuplicateSubmissionHeld(t *testing.T, s *testServer) {
	t.Helper()
	first := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000011", "Katherine", "Johnson"))
	assertStatus(t, submitDraft(t, s, tokenOwner, first.Reference, 1, ""), http.StatusOK)
	second := createDraft(t, s, tokenOther, "individual", "full", individualWith("000000011", "Different", "Name"))
	duplicateRec := submitDraft(t, s, tokenOther, second.Reference, 1, "")
	assertStatus(t, duplicateRec, http.StatusOK)
	if strings.Contains(duplicateRec.Body.String(), first.Reference) || strings.Contains(duplicateRec.Body.String(), "Katherine") {
		t.Fatalf("duplicate submission disclosed holder: %s", duplicateRec.Body.String())
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, second.Reference); got != StateHeld {
		t.Fatalf("duplicate state = %q, want held", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM identity_record WHERE application = $1`, second.Reference); got != 0 {
		t.Fatalf("duplicate identity rows = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND target = 'identity-reservation' AND reason = 'duplicate_identity'`); got != 1 {
		t.Fatalf("duplicate refusal audit rows = %d, want 1", got)
	}
}

func assertTamperedSubmissionRejected(t *testing.T, s *testServer) {
	t.Helper()
	tampered := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000021", "Tampered", "Profile"))
	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_application_version SET profile = jsonb_set(profile, '{birth_date}', '"2030-01-01"')
	 WHERE application = $1 AND revision = 1`, tampered.Reference); err != nil {
		t.Fatalf("tamper profile: %v", err)
	}
	tamperedRec := submitDraft(t, s, tokenOwner, tampered.Reference, 1, "")
	assertStatus(t, tamperedRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, tamperedRec).Errors, "/profile/birth_date"); !ok || issue.Reason != "future_date" {
		t.Fatalf("tampered submit errors = %+v", decodeProblem(t, tamperedRec).Errors)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM identity_record WHERE application = $1`, tampered.Reference); got != 0 {
		t.Fatalf("tampered submit identity rows = %d, want 0", got)
	}
}

func assertWithdrawDraftPaths(t *testing.T, s *testServer) {
	t.Helper()
	withdrawDraft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000031", "Withdraw", "Me"))
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, withdrawPath("draft-absent"),
		actionBody(t, 1, "missing"), ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOther, http.MethodPost, withdrawPath(withdrawDraft.Reference),
		actionBody(t, 1, "not mine"), ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodPost, withdrawPath(withdrawDraft.Reference),
		actionBody(t, 1, "wrong office"), ""), http.StatusNotFound)
	missingReason := s.request(t, tokenOwner, http.MethodPost, withdrawPath(withdrawDraft.Reference),
		mustJSON(t, map[string]any{"revision": 1}), "")
	assertStatus(t, missingReason, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, missingReason).Errors, "/reason"); !ok || issue.Reason != "missing" {
		t.Fatalf("withdraw missing reason errors = %+v", decodeProblem(t, missingReason).Errors)
	}
	blankReason := s.request(t, tokenOwner, http.MethodPost, withdrawPath(withdrawDraft.Reference),
		actionBody(t, 1, "  "), "")
	assertStatus(t, blankReason, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, blankReason).Errors, "/reason"); !ok || issue.Reason != "blank" {
		t.Fatalf("withdraw blank reason errors = %+v", decodeProblem(t, blankReason).Errors)
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, withdrawPath(withdrawDraft.Reference),
		actionBody(t, 2, "stale"), ""), http.StatusConflict)
	withdrawn := s.request(t, tokenOwner, http.MethodPost, withdrawPath(withdrawDraft.Reference),
		actionBody(t, 1, "draft no longer needed"), "")
	assertStatus(t, withdrawn, http.StatusOK)
	if decodeApp(t, withdrawn).State != StateCancelled {
		t.Fatalf("withdrawn draft state = %q", decodeApp(t, withdrawn).State)
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, withdrawPath(withdrawDraft.Reference),
		actionBody(t, 1, "again"), ""), http.StatusConflict)
}

func assertUnsubmittedDecisionConflicts(t *testing.T, s *testServer) {
	t.Helper()
	draftX := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000041", "Draft", "X"))
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(draftX.Reference),
		actionBody(t, 1, "fix"), ""), http.StatusConflict)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, rejectPath(draftX.Reference),
		actionBody(t, 1, "fix"), ""), http.StatusConflict)
}

func assertReturnWorkflowAndReturnedWithdrawal(t *testing.T, s *testServer) {
	t.Helper()
	y := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000051", "Return", "Me"))
	assertStatus(t, submitDraft(t, s, tokenOwner, y.Reference, 1, ""), http.StatusOK)
	returnMissingRev := s.request(t, tokenCheckerA, http.MethodPost, returnPath(y.Reference),
		mustJSON(t, map[string]any{"reason": "fix"}), "")
	assertStatus(t, returnMissingRev, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, returnMissingRev).Errors, "/revision"); !ok || issue.Reason != "missing" {
		t.Fatalf("return missing revision errors = %+v", decodeProblem(t, returnMissingRev).Errors)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(y.Reference),
		actionBody(t, 1, " "), ""), http.StatusUnprocessableEntity)
	longReason := strings.Repeat("a", 501)
	longRec := s.request(t, tokenCheckerA, http.MethodPost, returnPath(y.Reference),
		actionBody(t, 1, longReason), "")
	assertStatus(t, longRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, longRec).Errors, "/reason"); !ok || issue.Reason != "too_long" {
		t.Fatalf("long return reason errors = %+v", decodeProblem(t, longRec).Errors)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(y.Reference),
		actionBody(t, 2, "stale"), ""), http.StatusConflict)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath("draft-absent"),
		actionBody(t, 1, "missing"), ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(y.Reference),
		actionBody(t, 1, "correct address"), ""), http.StatusOK)

	reviseReturned := s.request(t, tokenOwner, http.MethodPost, revisePath(y.Reference),
		mustJSON(t, map[string]any{
			"revision": 1,
			"profile":  individualWith("000000051", "Return", "Corrected"),
		}), "")
	assertStatus(t, reviseReturned, http.StatusOK)
	if app := decodeApp(t, reviseReturned); app.State != StateDraft || app.Revision != 2 {
		t.Fatalf("revised returned app = %+v", app)
	}
	if got := scalarString(t, s.store, `SELECT state FROM identity_record WHERE application = $1`, y.Reference); got != duplicateStatePending {
		t.Fatalf("reservation state before withdraw = %q, want pending", got)
	}
	withdrawReturned := s.request(t, tokenOwner, http.MethodPost, withdrawPath(y.Reference),
		actionBody(t, 2, "cancel after return correction"), "")
	assertStatus(t, withdrawReturned, http.StatusOK)
	if got := scalarString(t, s.store, `SELECT state FROM identity_record WHERE application = $1`, y.Reference); got != "released" {
		t.Fatalf("reservation state after returned withdraw = %q, want released", got)
	}
}

func assertRejectWithoutReservationNotFound(t *testing.T, s *testServer) {
	t.Helper()
	s.addCivilRecord("000000061", "Reject NoReservation")
	z := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000061", "Reject", "NoReservation"))
	assertStatus(t, submitDraft(t, s, tokenOwner, z.Reference, 1, ""), http.StatusOK)
	if _, err := s.store.Exec(t.Context(), `DELETE FROM identity_record WHERE application = $1`, z.Reference); err != nil {
		t.Fatalf("delete pending reservation: %v", err)
	}
	one := 1
	reason := "missing reservation reject"
	checker := auth.Principal{
		ID: domain.PrincipalID("principal-checker-a"), Roles: []auth.Role{auth.RoleChecker},
		Office: "A", Offices: []auth.Office{"A"},
	}
	if _, err := s.svc.Reject(t.Context(), checker, "req-reject-no-res", z.Reference,
		ReasonRequest{Revision: &one, Reason: &reason}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("reject without reservation error = %v, want ErrNotFound", err)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, z.Reference); got != StateSubmitted {
		t.Fatalf("state after failed reject = %q, want submitted", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND request_id = 'req-reject-no-res' AND target = $1 AND reason = 'not_found'`, z.Reference); got != 1 {
		t.Fatalf("reject without reservation refusal audit rows = %d, want 1", got)
	}
}

func TestReviseResolveApproveErrorAndHoldPaths(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Revise", "Me"))
	profile := individualWith("000000001", "Revise", "Me")
	profileBody := mustJSON(t, map[string]any{"revision": 1, "profile": profile})

	assertReviseErrorPaths(t, s, draft.Reference, profileBody)
	assertReviseSuccessPaths(t, s, draft.Reference, profile, profileBody)
	assertSubmittedDraftReviseConflict(t, newTestServer(t))
	assertCandidateResolutionPaths(t, s, draft.Reference)
	assertApproveValidationAndEditionErrors(t, newTestServer(t))
	assertApproveMissingIdentityRaceAndNilAllocator(t, newTestServer(t))
}

func assertReviseErrorPaths(t *testing.T, s *testServer, reference, profileBody string) {
	t.Helper()
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, revisePath("draft-absent"), profileBody, ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOther, http.MethodPost, revisePath(reference), profileBody, ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodPost, revisePath(reference), profileBody, ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, revisePath(reference), profileBody, ""), http.StatusForbidden)
	missingProfile := s.request(t, tokenOwner, http.MethodPost, revisePath(reference),
		mustJSON(t, map[string]any{"revision": 1}), "")
	assertStatus(t, missingProfile, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, missingProfile).Errors, "/profile"); !ok || issue.Reason != "missing" {
		t.Fatalf("revise missing profile errors = %+v", decodeProblem(t, missingProfile).Errors)
	}
	nullProfile := s.request(t, tokenOwner, http.MethodPost, revisePath(reference), `{"revision":1,"profile":null}`, "")
	assertStatus(t, nullProfile, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, nullProfile).Errors, "/profile"); !ok || issue.Reason != "missing" {
		t.Fatalf("revise null profile errors = %+v", decodeProblem(t, nullProfile).Errors)
	}
	profile := individualWith("000000001", "Revise", "Me")
	unknownProfile := s.request(t, tokenOwner, http.MethodPost, revisePath(reference),
		mustJSON(t, map[string]any{"revision": 1, "profile": map[string]any{"unknown_field": 1}}), "")
	assertStatus(t, unknownProfile, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, unknownProfile).Errors, "/profile"); !ok || issue.Reason != "invalid" {
		t.Fatalf("revise unknown field errors = %+v", decodeProblem(t, unknownProfile).Errors)
	}
	futureProfile := individualWith("000000001", "Revise", "Me")
	futureProfile["birth_date"] = "2030-01-01"
	futureRec := s.request(t, tokenOwner, http.MethodPost, revisePath(reference),
		mustJSON(t, map[string]any{"revision": 1, "profile": futureProfile}), "")
	assertStatus(t, futureRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, futureRec).Errors, "/profile/birth_date"); !ok || issue.Reason != "future_date" {
		t.Fatalf("revise future birth errors = %+v", decodeProblem(t, futureRec).Errors)
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, revisePath(reference),
		mustJSON(t, map[string]any{"revision": 2, "profile": profile}), ""), http.StatusConflict)
}

func assertReviseSuccessPaths(t *testing.T, s *testServer, reference string, profile map[string]any, profileBody string) {
	t.Helper()
	revised := s.request(t, tokenOwner, http.MethodPost, revisePath(reference), profileBody, "")
	assertStatus(t, revised, http.StatusOK)
	revisedApp := decodeApp(t, revised)
	if revisedApp.State != StateDraft || revisedApp.Revision != 2 {
		t.Fatalf("revised draft app = %+v", revisedApp)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'draft_revised' AND previous_state = 'draft' AND next_state = 'draft' AND target_revision = 2`,
		reference); got != 1 {
		t.Fatalf("draft revise history rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM registration_decision WHERE target = $1 AND action = 'revised' AND target_revision = 2`,
		reference); got != 1 {
		t.Fatalf("draft revise decision rows = %d, want 1", got)
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, revisePath(reference), profileBody, ""), http.StatusConflict)
	longReason := strings.Repeat("a", 501)
	tooLongRevise := s.request(t, tokenOwner, http.MethodPost, revisePath(reference),
		mustJSON(t, map[string]any{"revision": 2, "reason": longReason, "profile": profile}), "")
	assertStatus(t, tooLongRevise, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, tooLongRevise).Errors, "/reason"); !ok || issue.Reason != "too_long" {
		t.Fatalf("revise long optional reason errors = %+v", decodeProblem(t, tooLongRevise).Errors)
	}
}

func assertSubmittedDraftReviseConflict(t *testing.T, s *testServer) {
	t.Helper()
	submitted := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000002", "Submitted", "Rev"))
	assertStatus(t, submitDraft(t, s, tokenOwner, submitted.Reference, 1, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, revisePath(submitted.Reference),
		mustJSON(t, map[string]any{"revision": 1, "profile": individualWith("000000002", "Submitted", "Rev")}), ""), http.StatusConflict)
}

func assertCandidateResolutionPaths(t *testing.T, s *testServer, draftReference string) {
	t.Helper()
	first := createDraft(t, s, tokenOther, "individual", "full", individualWith("000000011", "Katherine", "Johnson"))
	assertStatus(t, submitDraft(t, s, tokenOther, first.Reference, 1, ""), http.StatusOK)
	heldDraft := createDraft(t, s, tokenThird, "individual", "full", individualWith("000000012", "Katherine", "Johnson"))
	assertStatus(t, submitDraft(t, s, tokenThird, heldDraft.Reference, 1, ""), http.StatusOK)
	staffRec := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/"+heldDraft.Reference, "", "")
	assertStatus(t, staffRec, http.StatusOK)
	candidateRef := decodeApp(t, staffRec).Candidates[0].CandidateReference
	resolveBase := "/api/v1/registrations/" + heldDraft.Reference + "/candidates/"
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		"/api/v1/registrations/absent/candidates/identity-x/resolve",
		mustJSON(t, map[string]any{"revision": 1, "resolution": "distinct", "reason": "x"}), ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, resolveBase+candidateRef+"/resolve",
		mustJSON(t, map[string]any{"revision": 1, "reason": "x"}), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, resolveBase+candidateRef+"/resolve",
		mustJSON(t, map[string]any{"revision": 1, "resolution": "maybe", "reason": "x"}), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, resolveBase+candidateRef+"/resolve",
		mustJSON(t, map[string]any{"revision": 1, "resolution": "distinct"}), ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, resolveBase+candidateRef+"/resolve",
		mustJSON(t, map[string]any{"revision": 2, "resolution": "distinct", "reason": "x"}), ""), http.StatusConflict)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, resolveBase+"identity-absent/resolve",
		mustJSON(t, map[string]any{"revision": 1, "resolution": "distinct", "reason": "x"}), ""), http.StatusNotFound)
	confirmedRec := s.request(t, tokenCheckerA, http.MethodPost, resolveBase+candidateRef+"/resolve",
		mustJSON(t, map[string]any{"revision": 1, "resolution": "confirmed", "reason": "same person confirmed"}), "")
	assertStatus(t, confirmedRec, http.StatusOK)
	confirmedApp := decodeApp(t, confirmedRec)
	if confirmedApp.State != StateHeld || len(confirmedApp.Holds) != 1 || confirmedApp.Holds[0] != HoldPossibleMatchConfirmed {
		t.Fatalf("confirmed resolution app = %+v", confirmedApp)
	}
	if got := scalarString(t, s.store,
		`SELECT resolution FROM review_candidate WHERE application = $1 AND revision = 1 AND candidate_reference = $2`,
		heldDraft.Reference, candidateRef); got != duplicate.ResolutionConfirmed {
		t.Fatalf("stored resolution after confirm = %q", got)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, resolveBase+candidateRef+"/resolve",
		mustJSON(t, map[string]any{"revision": 1, "resolution": "distinct", "reason": "again"}), ""), http.StatusConflict)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		"/api/v1/registrations/"+draftReference+"/candidates/identity-x/resolve",
		mustJSON(t, map[string]any{"revision": 2, "resolution": "distinct", "reason": "x"}), ""), http.StatusConflict)
}

func assertApproveValidationAndEditionErrors(t *testing.T, s *testServer) {
	t.Helper()
	s.addCivilRecord("000000031", "Approve Errors")
	appDraft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000031", "Approve", "Errors"))
	assertStatus(t, submitDraft(t, s, tokenOwner, appDraft.Reference, 1, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath("draft-absent"),
		approveBody(t, 1), ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, approvePath(appDraft.Reference),
		approveBody(t, 1), ""), http.StatusForbidden)
	approveMissing := s.request(t, tokenCheckerA, http.MethodPost, approvePath(appDraft.Reference), "{}", "")
	assertStatus(t, approveMissing, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, approveMissing).Errors, "/revision"); !ok || issue.Reason != "missing" {
		t.Fatalf("approve missing revision errors = %+v", decodeProblem(t, approveMissing).Errors)
	}
	longReason := strings.Repeat("a", 501)
	approveLong := s.request(t, tokenCheckerA, http.MethodPost, approvePath(appDraft.Reference),
		mustJSON(t, map[string]any{"revision": 1, "reason": longReason}), "")
	assertStatus(t, approveLong, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, approveLong).Errors, "/reason"); !ok || issue.Reason != "too_long" {
		t.Fatalf("approve long reason errors = %+v", decodeProblem(t, approveLong).Errors)
	}

	altPack := *s.pack
	altPack.Edition = "EXAMPLE-2"
	altSvc := NewService(s.store, &altPack, s.dupSvc, testAllocator{svc: s.tinSvc}, s.writer, s.clock)
	one := 1
	checker := auth.Principal{
		ID: domain.PrincipalID("principal-checker-a"), Roles: []auth.Role{auth.RoleChecker},
		Office: "A", Offices: []auth.Office{"A"},
	}
	if _, err := altSvc.Approve(t.Context(), checker, "req-edition", appDraft.Reference,
		ApproveRequest{Revision: &one}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("approve stale edition error = %v, want ErrConflict", err)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, appDraft.Reference); got != StateSubmitted {
		t.Fatalf("state after stale edition approve = %q, want submitted", got)
	}
}

func assertApproveMissingIdentityRaceAndNilAllocator(t *testing.T, s *testServer) {
	t.Helper()
	s.addCivilRecord("000000041", "Missing Identity")
	s.addCivilRecord("000000051", "Approval Race")
	s.addCivilRecord("000000061", "Nil Allocator")
	subjectDraft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000041", "Missing", "Identity"))
	assertStatus(t, submitDraft(t, s, tokenOwner, subjectDraft.Reference, 1, ""), http.StatusOK)
	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_application_version SET profile = profile - 'identity'
		 WHERE application = $1 AND revision = 1`, subjectDraft.Reference); err != nil {
		t.Fatalf("remove stored identity: %v", err)
	}
	subjectRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(subjectDraft.Reference),
		approveBody(t, 1), "")
	assertStatus(t, subjectRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, subjectRec).Errors, "/profile"); !ok || issue.Reason != "invalid" {
		t.Fatalf("approve missing identity errors = %+v", decodeProblem(t, subjectRec).Errors)
	}

	raceDraft := createDraft(t, s, tokenOther, "individual", "full", individualWith("000000051", "Approval", "Race"))
	assertStatus(t, submitDraft(t, s, tokenOther, raceDraft.Reference, 1, ""), http.StatusOK)
	if _, err := s.store.Exec(t.Context(),
		`UPDATE identity_record SET state = 'released' WHERE application = $1`, raceDraft.Reference); err != nil {
		t.Fatalf("release race reservation: %v", err)
	}
	if _, err := s.store.Exec(t.Context(),
		`INSERT INTO identity_record
		 (reference, kind, issuer, document_kind, number, official_name, alias, birth_date,
		  locality, application, revision, lineage, party, office, state, pack_version,
		  created_at, updated_at)
		 VALUES ('identity-race-other', 'individual', 'HOME', 'card', '000000051', 'Other', '', '', '',
		         'other-application', 1, 'other-application', '', 'A', 'pending', 'EXAMPLE-1', $1, $1)`,
		fixedInstant); err != nil {
		t.Fatalf("insert racing identity: %v", err)
	}
	raceRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(raceDraft.Reference),
		approveBody(t, 1), "")
	assertStatus(t, raceRec, http.StatusConflict)
	assertExactHold(t, s, tokenOther, raceDraft.Reference, "other-application")
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, raceDraft.Reference); got != StateHeld {
		t.Fatalf("state after racing approval = %q, want held", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND target = 'identity-recheck' AND reason = 'duplicate_identity'`); got != 1 {
		t.Fatalf("racing approval refusal audit rows = %d, want 1", got)
	}

	nilDraft := createDraft(t, s, tokenThird, "individual", "full", individualWith("000000061", "Nil", "Allocator"))
	assertStatus(t, submitDraft(t, s, tokenThird, nilDraft.Reference, 1, ""), http.StatusOK)
	s.svc.tins = nil
	nilRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(nilDraft.Reference),
		approveBody(t, 1), "")
	assertStatus(t, nilRec, http.StatusServiceUnavailable)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 0 {
		t.Fatalf("taxpayer rows after nil allocator = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party`); got != 0 {
		t.Fatalf("party rows after nil allocator = %d, want 0", got)
	}
}

func TestApproveNewCheckHoldMovesApplicationToHeld(t *testing.T) {
	t.Parallel()
	hold := false
	s := newTestServerWith(t, WithCheckGate(CheckGateFunc(func(context.Context, pgx.Tx, CheckRequest) (CheckResult, error) {
		if hold {
			return CheckResult{Clear: false, Reasons: []string{"bank_check_pending"}}, nil
		}
		return CheckResult{Clear: true}, nil
	})))
	draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	hold = true
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusConflict)
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, draft.Reference); got != StateHeld {
		t.Fatalf("state after approval hold = %q, want held", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_application WHERE reference = $1 AND holds = ARRAY['bank_check_pending']`, draft.Reference); got != 1 {
		t.Fatalf("stored approval hold rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_held' AND previous_state = 'submitted' AND next_state = 'held' AND reason = 'bank_check_pending'`,
		draft.Reference); got != 1 {
		t.Fatalf("approval hold history rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM registration_decision WHERE target = $1 AND action = 'held' AND reason = 'bank_check_pending'`,
		draft.Reference); got != 1 {
		t.Fatalf("approval hold decision rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 0 {
		t.Fatalf("taxpayer rows after approval hold = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party`); got != 0 {
		t.Fatalf("party rows after approval hold = %d, want 0", got)
	}
	if got := scalarString(t, s.store, `SELECT state FROM identity_record WHERE application = $1`, draft.Reference); got != duplicateStatePending {
		t.Fatalf("reservation state after approval hold = %q, want pending", got)
	}
}

func TestLookupAndOwnProfileEmptyActorAndCorruptPartyPaths(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)

	first := completeSubmittedIndividual(t, s)
	firstApprove := s.request(t, tokenCheckerA, http.MethodPost, approvePath(first), approveBody(t, 1), "")
	assertStatus(t, firstApprove, http.StatusOK)
	firstApp := decodeApp(t, firstApprove)
	tinA := firstApp.Taxpayer.TIN

	secondDraft := createDraft(t, s, tokenOther, "individual", "full", individualWith("000000009", "Grace", "Hopper"))
	assertStatus(t, submitDraft(t, s, tokenOther, secondDraft.Reference, 1, ""), http.StatusOK)
	secondApprove := s.request(t, tokenCheckerA, http.MethodPost, approvePath(secondDraft.Reference), approveBody(t, 1), "")
	assertStatus(t, secondApprove, http.StatusOK)
	secondApp := decodeApp(t, secondApprove)
	tinB := secondApp.Taxpayer.TIN

	if _, err := s.svc.LookupByTIN(t.Context(), auth.Principal{}, "req-empty-actor", tinA); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty actor lookup error = %v, want forbidden", err)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND request_id = 'req-empty-actor' AND target = 'taxpayer-lookup' AND reason = 'forbidden'`); got != 1 {
		t.Fatalf("empty actor lookup audit rows = %d, want 1", got)
	}
	if _, err := s.svc.OwnProfile(t.Context(), auth.Principal{}, "req-empty-profile"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty actor own profile error = %v, want forbidden", err)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND request_id = 'req-empty-profile' AND target = 'own-profile' AND reason = 'forbidden'`); got != 1 {
		t.Fatalf("empty actor own profile audit rows = %d, want 1", got)
	}
	assertStatus(t, s.request(t, tokenMakerBadOffice, http.MethodGet, "/api/v1/taxpayers/"+tinA, "", ""), http.StatusForbidden)

	if _, err := s.store.Exec(t.Context(), `DELETE FROM taxpayer WHERE party = $1`, firstApp.Party); err != nil {
		t.Fatalf("delete first taxpayer: %v", err)
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, "/api/v1/profile", "", ""), http.StatusInternalServerError)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/taxpayers/"+tinA, "", ""), http.StatusNotFound)

	if _, err := s.store.Exec(t.Context(), `DELETE FROM party_profile_version WHERE party = $1`, secondApp.Party); err != nil {
		t.Fatalf("delete second party profile: %v", err)
	}
	assertStatus(t, s.request(t, tokenOther, http.MethodGet, "/api/v1/profile", "", ""), http.StatusInternalServerError)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/taxpayers/"+tinB, "", ""), http.StatusInternalServerError)
}
