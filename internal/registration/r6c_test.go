package registration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestApproveTwiceWithSameIdempotencyKeyCreatesOnePartyTaxpayerTINAndDecision(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	reference := completeSubmittedIndividual(t, s)

	first := s.request(t, tokenCheckerA, http.MethodPost, approvePath(reference),
		approveBody(t, 1), "approve-key")
	approved := r6cAssertFirstApproval(t, s, reference, first)
	second := s.request(t, tokenCheckerA, http.MethodPost, approvePath(reference),
		approveBody(t, 1), "approve-key")
	assertStatus(t, second, http.StatusOK)
	if second.Body.String() != first.Body.String() {
		t.Fatalf("idempotent approval replay body = %q, want %q", second.Body.String(), first.Body.String())
	}

	tin := approved.Taxpayer.TIN
	r6cAssertApprovalStorage(t, s, reference, approved, tin)
	r6cAssertProfileAndTaxpayerViews(t, s, approved, tin)
	r6cAssertDifferentKeyConflict(t, s, reference)
}

func r6cAssertFirstApproval(t *testing.T, s *testServer, _ string, first *httptest.ResponseRecorder) Application {
	t.Helper()
	assertStatus(t, first, http.StatusOK)
	approved := decodeApp(t, first)
	if approved.State != StateCompleted || approved.Revision != 1 {
		t.Fatalf("approved app = %+v", approved)
	}
	if approved.Party == "" || approved.TaxpayerRef == "" || approved.Taxpayer == nil {
		t.Fatalf("approved bindings = %+v", approved)
	}
	tin := approved.Taxpayer.TIN
	if tin != "000000012" || approved.Taxpayer.Status != "active" || approved.Taxpayer.RegisteredOn != "2026-12-15" {
		t.Fatalf("approved taxpayer = %+v", approved.Taxpayer)
	}
	if approved.CompletedAt == nil || !approved.CompletedAt.Equal(fixedInstant) {
		t.Fatalf("completed_at = %v, want %v", approved.CompletedAt, fixedInstant)
	}
	if !s.pack.TINRule().ValidTIN(tin) {
		t.Fatalf("issued TIN %q fails pack validation", tin)
	}
	return approved
}

func r6cAssertApprovalStorage(t *testing.T, s *testServer, reference string, approved Application, tin string) {
	t.Helper()
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 1 {
		t.Fatalf("taxpayer rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(DISTINCT tin) FROM taxpayer`); got != 1 {
		t.Fatalf("distinct TIN rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party`); got != 1 {
		t.Fatalf("party rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_profile_version`); got != 1 {
		t.Fatalf("party profile rows = %d, want 1", got)
	}
	if got := scalarString(t, s.store, `SELECT owner FROM party WHERE reference = $1`, approved.Party); got != "principal-owner" {
		t.Fatalf("party owner binding = %q", got)
	}
	if got := scalarString(t, s.store, `SELECT application FROM party WHERE reference = $1`, approved.Party); got != reference {
		t.Fatalf("party application binding = %q", got)
	}
	if got := scalarString(t, s.store, `SELECT party FROM taxpayer WHERE tin = $1`, tin); got != approved.Party {
		t.Fatalf("taxpayer party binding = %q, want %q", got, approved.Party)
	}
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE tin = $1`, tin); got != "active" {
		t.Fatalf("taxpayer status = %q", got)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM identity_record WHERE application = $1 AND party = $2`, reference, approved.Party); got != "active" {
		t.Fatalf("identity reservation state = %q, want active", got)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->>'given_names' FROM party_profile_version WHERE party = $1 AND revision = 1`, approved.Party); got != "Ada" {
		t.Fatalf("stored party profile given names = %q", got)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM party_application WHERE reference = $1`, reference); got != StateCompleted {
		t.Fatalf("stored application state = %q, want completed", got)
	}
	if got := scalarString(t, s.store,
		`SELECT party_ref FROM party_application WHERE reference = $1`, reference); got != approved.Party {
		t.Fatalf("stored application party_ref = %q", got)
	}
	r6cAssertApprovalHistory(t, s, reference, approved)
}

func r6cAssertApprovalHistory(t *testing.T, s *testServer, reference string, approved Application) {
	t.Helper()
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_application WHERE reference = $1 AND taxpayer_ref = $2 AND completed_at = $3`,
		reference, approved.TaxpayerRef, fixedInstant); got != 1 {
		t.Fatalf("stored completion binding rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM registration_decision WHERE target = $1 AND action = 'approved' AND actor = 'principal-checker-a' AND office = 'A' AND target_revision = 1`,
		reference); got != 1 {
		t.Fatalf("approved decision rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_approved' AND previous_state = 'submitted' AND next_state = 'approved'`,
		reference); got != 1 {
		t.Fatalf("approval history rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'registration_completed' AND previous_state = 'approved' AND next_state = 'completed'`,
		reference); got != 1 {
		t.Fatalf("completion history rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'tin_assigned'`, approved.TaxpayerRef); got != 1 {
		t.Fatalf("taxpayer TIN history rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 2 {
		t.Fatalf("sequence after one approval = %d, want 2", got)
	}
}

func r6cAssertProfileAndTaxpayerViews(t *testing.T, s *testServer, approved Application, tin string) {
	t.Helper()
	ownProfile := s.request(t, tokenOwner, http.MethodGet, "/api/v1/profile", "", "")
	assertStatus(t, ownProfile, http.StatusOK)
	view := decodeView(t, ownProfile)
	if view.Party != approved.Party || view.Taxpayer.TIN != tin || view.DisplayName != "Ada Lovelace" ||
		view.Profile.GivenNames == nil || *view.Profile.GivenNames != "Ada" || view.Taxpayer.Status != "active" {
		t.Fatalf("own profile view = %+v", view)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND actor = 'principal-owner' AND target = $1 AND reason = 'own_profile_read'`,
		approved.Party); got != 1 {
		t.Fatalf("own profile protected read audit rows = %d, want 1", got)
	}

	lookup := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/taxpayers/"+tin, "", "")
	assertStatus(t, lookup, http.StatusOK)
	looked := decodeView(t, lookup)
	if looked.Taxpayer.TIN != tin || looked.Party != approved.Party || looked.Profile.FamilyName == nil ||
		*looked.Profile.FamilyName != "Lovelace" {
		t.Fatalf("TIN lookup view = %+v", looked)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'protected_read' AND actor = 'principal-checker-a' AND target = $1 AND reason = 'taxpayer_lookup'`,
		approved.Party); got != 1 {
		t.Fatalf("TIN lookup audit rows = %d, want 1", got)
	}
	assertStatus(t, s.request(t, tokenMakerA, http.MethodGet, "/api/v1/taxpayers/"+tin, "", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenAuditorA, http.MethodGet, "/api/v1/taxpayers/"+tin, "", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerB, http.MethodGet, "/api/v1/taxpayers/"+tin, "", ""), http.StatusNotFound)
	forbiddenLookup := s.request(t, tokenOwner, http.MethodGet, "/api/v1/taxpayers/"+tin, "", "")
	assertStatus(t, forbiddenLookup, http.StatusForbidden)
	invalidLookup := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/taxpayers/123", "", "")
	assertStatus(t, invalidLookup, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, invalidLookup).Errors, "/tin"); !ok || issue.Reason != "invalid_format" {
		t.Fatalf("invalid TIN lookup errors = %+v", decodeProblem(t, invalidLookup).Errors)
	}
	unknownLookup := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/taxpayers/000000024", "", "")
	assertStatus(t, unknownLookup, http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOther, http.MethodGet, "/api/v1/profile", "", ""), http.StatusNotFound)
}

func r6cAssertDifferentKeyConflict(t *testing.T, s *testServer, reference string) {
	t.Helper()
	differentKey := s.request(t, tokenCheckerA, http.MethodPost, approvePath(reference),
		approveBody(t, 1), "approve-key-2")
	assertStatus(t, differentKey, http.StatusConflict)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 1 {
		t.Fatalf("taxpayer rows after second approval attempt = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party`); got != 1 {
		t.Fatalf("party rows after second approval attempt = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM registration_decision WHERE target = $1 AND action = 'approved'`, reference); got != 1 {
		t.Fatalf("approved decision rows after second attempt = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 2 {
		t.Fatalf("sequence after second approval attempt = %d, want 2", got)
	}
}

func TestApproveOnHeldLeavesNoTaxpayerOrParty(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	first := createDraft(t, s, tokenOther, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenOther, first.Reference, 1, ""), http.StatusOK)
	heldDraft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000002", "Ada", "Lovelace"))
	heldRec := submitDraft(t, s, tokenOwner, heldDraft.Reference, 1, "")
	assertStatus(t, heldRec, http.StatusOK)
	if decodeApp(t, heldRec).State != StateHeld {
		t.Fatalf("held state = %q", decodeApp(t, heldRec).State)
	}
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(heldDraft.Reference),
		approveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusConflict)
	if decodeProblem(t, approveRec).Detail != "conflict" {
		t.Fatalf("held approval problem = %+v", decodeProblem(t, approveRec))
	}
	staleHeld := s.request(t, tokenCheckerA, http.MethodPost, approvePath(heldDraft.Reference),
		approveBody(t, 2), "")
	assertStatus(t, staleHeld, http.StatusConflict)
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, heldDraft.Reference); got != StateHeld {
		t.Fatalf("state after held approval = %q, want held", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 0 {
		t.Fatalf("taxpayer rows after held approval = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party`); got != 0 {
		t.Fatalf("party rows after held approval = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 1 {
		t.Fatalf("sequence after held approval = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM registration_decision WHERE target = $1 AND action = 'approved'`, heldDraft.Reference); got != 0 {
		t.Fatalf("approved decisions after held approval = %d, want 0", got)
	}
}

func TestApproveWhileCheckGateUnclearLeavesNoTaxpayerOrParty(t *testing.T) {
	t.Parallel()
	s := newTestServerWith(t, WithCheckGate(CheckGateFunc(func(context.Context, pgx.Tx, CheckRequest) (CheckResult, error) {
		return CheckResult{Clear: false, Reasons: []string{"bank_check_pending"}}, nil
	})))
	draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	submitRec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, submitRec, http.StatusOK)
	if app := decodeApp(t, submitRec); app.State != StateHeld || len(app.Holds) != 1 || app.Holds[0] != "bank_check_pending" {
		t.Fatalf("gated submission = %+v", app)
	}
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), approveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusConflict)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 0 {
		t.Fatalf("taxpayer rows = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party`); got != 0 {
		t.Fatalf("party rows = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 1 {
		t.Fatalf("sequence = %d, want 1", got)
	}
}

func TestApproveStaleReviewLeavesNoAdditionalTaxpayerOrTIN(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	firstDraft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenOwner, firstDraft.Reference, 1, ""), http.StatusOK)

	returnRec := s.request(t, tokenCheckerA, http.MethodPost, returnPath(firstDraft.Reference),
		actionBody(t, 1, "clarify address"), "")
	assertStatus(t, returnRec, http.StatusOK)
	reviseRec := s.request(t, tokenOwner, http.MethodPost, revisePath(firstDraft.Reference),
		mustJSON(t, map[string]any{
			"revision": 1,
			"profile":  individualWith("000000001", "Ada", "Lovelace"),
		}), "")
	assertStatus(t, reviseRec, http.StatusOK)
	assertStatus(t, submitDraft(t, s, tokenOwner, firstDraft.Reference, 2, ""), http.StatusOK)

	stale := s.request(t, tokenCheckerA, http.MethodPost, approvePath(firstDraft.Reference),
		approveBody(t, 1), "")
	assertStatus(t, stale, http.StatusConflict)
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, firstDraft.Reference); got != StateSubmitted {
		t.Fatalf("state after stale approval = %q, want submitted", got)
	}
	if got := scalarInt(t, s.store, `SELECT revision FROM party_application WHERE reference = $1`, firstDraft.Reference); got != 2 {
		t.Fatalf("revision after stale approval = %d, want 2", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 0 {
		t.Fatalf("taxpayer rows after stale approval = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party`); got != 0 {
		t.Fatalf("party rows after stale approval = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 1 {
		t.Fatalf("sequence after stale approval = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM registration_decision WHERE target = $1 AND action = 'approved'`, firstDraft.Reference); got != 0 {
		t.Fatalf("approved decisions after stale approval = %d, want 0", got)
	}
}

func TestOrganisationFullCompletionDisplayNameAndSubmitRetry(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "organisation", "full", validOrganisation())
	firstSubmit := submitDraft(t, s, tokenOwner, draft.Reference, 1, "org-submit-key")
	assertStatus(t, firstSubmit, http.StatusOK)
	replaySubmit := submitDraft(t, s, tokenOwner, draft.Reference, 1, "org-submit-key")
	assertStatus(t, replaySubmit, http.StatusOK)
	if replaySubmit.Body.String() != firstSubmit.Body.String() {
		t.Fatalf("submit replay body = %q, want %q", replaySubmit.Body.String(), firstSubmit.Body.String())
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM identity_record WHERE application = $1`, draft.Reference); got != 1 {
		t.Fatalf("identity reservations after submit replay = %d, want 1", got)
	}
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), approveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	app := decodeApp(t, approveRec)
	if app.State != StateCompleted || app.Taxpayer == nil {
		t.Fatalf("organisation approved app = %+v", app)
	}
	if got := scalarString(t, s.store, `SELECT display_name FROM party WHERE reference = $1`, app.Party); got != "Example Holdings Ltd" {
		t.Fatalf("organisation party display name = %q", got)
	}
	if got := scalarString(t, s.store, `SELECT owner FROM party WHERE reference = $1`, app.Party); got != "principal-owner" {
		t.Fatalf("organisation party owner = %q", got)
	}
	if got := scalarString(t, s.store, `SELECT profile->>'legal_form' FROM party_profile_version WHERE party = $1 AND revision = 1`, app.Party); got != "company" {
		t.Fatalf("organisation stored legal form = %q", got)
	}
	lookupRec := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/taxpayers/"+app.Taxpayer.TIN, "", "")
	assertStatus(t, lookupRec, http.StatusOK)
	view := decodeView(t, lookupRec)
	if view.DisplayName != "Example Holdings Ltd" || view.Kind != "organisation" || view.Profile.CompanyNumber == nil {
		t.Fatalf("organisation lookup view = %+v", view)
	}
}

func TestInterruptedApprovalRollsBackPartyTaxpayerTINAndBothHistoryEvents(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)

	existingDraft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000009", "Grace", "Hopper"))
	assertStatus(t, submitDraft(t, s, tokenOwner, existingDraft.Reference, 1, ""), http.StatusOK)
	existingApprove := s.request(t, tokenCheckerA, http.MethodPost, approvePath(existingDraft.Reference),
		approveBody(t, 1), "")
	assertStatus(t, existingApprove, http.StatusOK)
	existingApp := decodeApp(t, existingApprove)
	if existingApp.Taxpayer == nil || existingApp.Taxpayer.TIN == "" {
		t.Fatalf("existing approval missing taxpayer: %+v", existingApp)
	}
	previousTIN := existingApp.Taxpayer.TIN
	if got := scalarInt(t, s.store, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 2 {
		t.Fatalf("sequence before interrupted approval = %d, want 2", got)
	}

	secondDraft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenOwner, secondDraft.Reference, 1, ""), http.StatusOK)
	installTriggerFailure(t, s.store, "fail_completion_history", ActionCompleted)

	interrupted := s.request(t, tokenCheckerA, http.MethodPost, approvePath(secondDraft.Reference),
		approveBody(t, 1), "")
	assertStatus(t, interrupted, http.StatusInternalServerError)
	if got := decodeProblem(t, interrupted); got.Detail != "internal server error" {
		t.Fatalf("interrupted approval problem = %+v", got)
	}

	r6cAssertInterruptedExistingState(t, s, existingApp, previousTIN)
	r6cAssertInterruptedSecondState(t, s, secondDraft.Reference)
}

func r6cAssertInterruptedExistingState(t *testing.T, s *testServer, existingApp Application, previousTIN string) {
	t.Helper()
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 1 {
		t.Fatalf("taxpayer rows after interrupted approval = %d, want 1", got)
	}
	if got := scalarString(t, s.store, `SELECT tin FROM taxpayer WHERE reference = $1`, existingApp.TaxpayerRef); got != previousTIN {
		t.Fatalf("existing taxpayer TIN changed to %q", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer WHERE tin <> $1`, previousTIN); got != 0 {
		t.Fatalf("additional taxpayer rows = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party`); got != 1 {
		t.Fatalf("party rows after interrupted approval = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_profile_version`); got != 1 {
		t.Fatalf("party profile rows after interrupted approval = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 2 {
		t.Fatalf("sequence after interrupted approval = %d, want 2", got)
	}
}

func r6cAssertInterruptedSecondState(t *testing.T, s *testServer, secondRef string) {
	t.Helper()
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, secondRef); got != StateSubmitted {
		t.Fatalf("second application state = %q, want submitted", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_application WHERE reference = $1 AND party_ref = '' AND taxpayer_ref = '' AND completed_at IS NULL`,
		secondRef); got != 1 {
		t.Fatalf("second application bindings after interrupt = %d, want clean row", got)
	}
	if got := scalarString(t, s.store, `SELECT state FROM identity_record WHERE application = $1`, secondRef); got != duplicateStatePending {
		t.Fatalf("second reservation state after interrupt = %q, want pending", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM registration_decision WHERE target = $1 AND action = 'approved'`, secondRef); got != 0 {
		t.Fatalf("second approved decisions after interrupt = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action IN ('application_approved', 'registration_completed')`,
		secondRef); got != 0 {
		t.Fatalf("second approval history rows after interrupt = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE action = 'tin_assigned'`); got != 1 {
		t.Fatalf("TIN assigned history rows after interrupt = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM idempotency_record WHERE state <> 'completed'`); got != 0 {
		t.Fatalf("leftover idempotency rows after interrupt = %d, want 0", got)
	}
	usable := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/taxpayers/000000024", "", "")
	assertStatus(t, usable, http.StatusNotFound)
}
