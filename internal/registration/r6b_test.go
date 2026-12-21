package registration

import (
	"net/http"
	"testing"
)

func TestDecisionIndependenceContributorAndCrossOfficeCheckerDenied(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenMakerCheckerA, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	if draft.Owner != "" || draft.Maker != "principal-maker-checker-a" {
		t.Fatalf("assisted draft = %+v", draft)
	}
	submitRec := submitDraft(t, s, tokenMakerCheckerA, draft.Reference, 1, "")
	assertStatus(t, submitRec, http.StatusOK)
	if decodeApp(t, submitRec).State != StateSubmitted {
		t.Fatalf("submitted state = %q", decodeApp(t, submitRec).State)
	}

	decisionCases := []struct {
		name   string
		token  string
		path   string
		body   string
		status int
		reason string
	}{
		{
			name: "contributor with checker role rejects", token: tokenMakerCheckerA,
			path: rejectPath(draft.Reference), body: actionBody(t, 1, "own work cannot be rejected"),
			status: http.StatusForbidden, reason: "forbidden",
		},
		{
			name: "contributor with checker role approves", token: tokenMakerCheckerA,
			path: approvePath(draft.Reference), body: approveBody(t, 1),
			status: http.StatusForbidden, reason: "forbidden",
		},
		{
			name: "contributor with checker role returns", token: tokenMakerCheckerA,
			path: returnPath(draft.Reference), body: actionBody(t, 1, "own work cannot be returned"),
			status: http.StatusForbidden, reason: "forbidden",
		},
		{
			name: "other office checker rejects", token: tokenCheckerB,
			path: rejectPath(draft.Reference), body: actionBody(t, 1, "out of office"),
			status: http.StatusNotFound, reason: "not_found",
		},
		{
			name: "other office checker approves", token: tokenCheckerB,
			path: approvePath(draft.Reference), body: approveBody(t, 1),
			status: http.StatusNotFound, reason: "not_found",
		},
	}
	for _, tc := range decisionCases {
		rec := s.request(t, tc.token, http.MethodPost, tc.path, tc.body, "")
		if rec.Code != tc.status {
			t.Fatalf("%s: status = %d, want %d; body=%s", tc.name, rec.Code, tc.status, rec.Body.String())
		}
		if got := scalarInt(t, s.store,
			`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND request_id <> '' AND reason = $1 AND target = 'registration-application'`,
			tc.reason); got < 1 {
			t.Fatalf("%s: refusal audit rows = %d, want at least 1", tc.name, got)
		}
	}

	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, draft.Reference); got != StateSubmitted {
		t.Fatalf("state after denied decisions = %q, want submitted", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM registration_decision WHERE target = $1 AND action IN ('rejected', 'returned', 'approved')`,
		draft.Reference); got != 0 {
		t.Fatalf("decision rows after denied decisions = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 0 {
		t.Fatalf("taxpayer rows after denied approval = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party`); got != 0 {
		t.Fatalf("party rows after denied approval = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 1 {
		t.Fatalf("sequence after denied approval = %d, want 1", got)
	}
}

func TestRejectionRequiresReasonAndResubmissionPreservesRejectionAndRerunsChecks(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)

	r6bAssertRejectReasonRequired(t, s, draft.Reference)
	r6bAssertRejectionRecordedAndReadable(t, s, draft.Reference)
	r6bAssertReviseAfterRejection(t, s, draft.Reference)
	r6bAssertResubmitRerunsChecks(t, s, draft.Reference)
}

func r6bAssertRejectReasonRequired(t *testing.T, s *testServer, reference string) {
	t.Helper()
	blankRec := s.request(t, tokenCheckerA, http.MethodPost, rejectPath(reference),
		actionBody(t, 1, "   "), "")
	assertStatus(t, blankRec, http.StatusUnprocessableEntity)
	problem := decodeProblem(t, blankRec)
	if issue, ok := findIssue(problem.Errors, "/reason"); !ok || issue.Reason != "blank" {
		t.Fatalf("blank rejection errors = %+v, want blank reason", problem.Errors)
	}
	missingRec := s.request(t, tokenCheckerA, http.MethodPost, rejectPath(reference),
		mustJSON(t, map[string]any{"revision": 1}), "")
	assertStatus(t, missingRec, http.StatusUnprocessableEntity)
	problem = decodeProblem(t, missingRec)
	if issue, ok := findIssue(problem.Errors, "/reason"); !ok || issue.Reason != "missing" {
		t.Fatalf("missing rejection errors = %+v, want missing reason", problem.Errors)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, reference); got != StateSubmitted {
		t.Fatalf("state after blank rejections = %q, want submitted", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM registration_decision WHERE target = $1 AND action = 'rejected'`, reference); got != 0 {
		t.Fatalf("rejected decisions after blank reasons = %d, want 0", got)
	}
}

func r6bAssertRejectionRecordedAndReadable(t *testing.T, s *testServer, reference string) {
	t.Helper()
	rejectRec := s.request(t, tokenCheckerA, http.MethodPost, rejectPath(reference),
		actionBody(t, 1, "identity document number needs correction"), "")
	assertStatus(t, rejectRec, http.StatusOK)
	rejected := decodeApp(t, rejectRec)
	if rejected.State != StateRejected {
		t.Fatalf("rejected state = %q", rejected.State)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, reference); got != StateRejected {
		t.Fatalf("stored rejected state = %q", got)
	}
	if got := scalarString(t, s.store, `SELECT state FROM identity_record WHERE application = $1 AND revision = 1`, reference); got != "rejected" {
		t.Fatalf("reservation state after rejection = %q, want rejected", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM registration_decision WHERE target = $1 AND action = 'rejected' AND reason = 'identity document number needs correction' AND actor = 'principal-checker-a'`,
		reference); got != 1 {
		t.Fatalf("rejected decisions = %d, want 1", got)
	}

	readRejected := s.request(t, tokenOwner, http.MethodGet, "/api/v1/registrations/"+reference, "", "")
	assertStatus(t, readRejected, http.StatusOK)
	rejectedView := decodeApp(t, readRejected)
	if rejectedView.State != StateRejected || len(rejectedView.Decisions) == 0 {
		t.Fatalf("rejected read = %+v", rejectedView)
	}
	foundReject := false
	for _, decision := range rejectedView.Decisions {
		if decision.Action == "rejected" && decision.Reason == "identity document number needs correction" && decision.Revision == 1 {
			foundReject = true
		}
	}
	if !foundReject {
		t.Fatalf("previous rejection missing from decisions: %+v", rejectedView.Decisions)
	}
}

func r6bAssertReviseAfterRejection(t *testing.T, s *testServer, reference string) {
	t.Helper()
	blankReviseRec := s.request(t, tokenOwner, http.MethodPost, revisePath(reference),
		mustJSON(t, map[string]any{"revision": 1, "reason": " ", "profile": individualWith("000000002", "Ada", "Lovelace")}), "")
	assertStatus(t, blankReviseRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, blankReviseRec).Errors, "/reason"); !ok || issue.Reason != "blank" {
		t.Fatalf("blank revise reason issue = %+v", decodeProblem(t, blankReviseRec).Errors)
	}
	if got := scalarInt(t, s.store, `SELECT revision FROM party_application WHERE reference = $1`, reference); got != 1 {
		t.Fatalf("revision after blank revise = %d, want 1", got)
	}

	corrected := individualWith("000000002", "Ada", "Lovelace")
	corrected["addresses"] = []any{
		map[string]any{
			"use": "physical", "first_line": "2 Corrected St", "locality": "Town",
			"region": "NORTH", "postal_code": "12345", "country": "HOME",
		},
	}
	reviseRec := s.request(t, tokenOwner, http.MethodPost, revisePath(reference),
		mustJSON(t, map[string]any{
			"revision": 1, "reason": "corrected identity document number", "profile": corrected,
		}), "")
	assertStatus(t, reviseRec, http.StatusOK)
	revised := decodeApp(t, reviseRec)
	if revised.State != StateDraft || revised.Revision != 2 {
		t.Fatalf("revised rejected app = %+v", revised)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, reference); got != StateDraft {
		t.Fatalf("stored state after revise = %q, want draft", got)
	}
	if got := scalarInt(t, s.store, `SELECT revision FROM party_application WHERE reference = $1`, reference); got != 2 {
		t.Fatalf("stored revision after revise = %d, want 2", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application_version WHERE application = $1`, reference); got != 2 {
		t.Fatalf("version rows after revise = %d, want 2", got)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->'identity'->>'document_number' FROM party_application_version WHERE application = $1 AND revision = 1`,
		reference); got != "000000001" {
		t.Fatalf("revision 1 identity = %q, want preserved 000000001", got)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->'identity'->>'document_number' FROM party_application_version WHERE application = $1 AND revision = 2`,
		reference); got != "000000002" {
		t.Fatalf("revision 2 identity = %q, want 000000002", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM registration_decision WHERE target = $1 AND action = 'rejected' AND reason = 'identity document number needs correction'`,
		reference); got != 1 {
		t.Fatalf("previous rejection no longer readable rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_revision_started' AND target_revision = 2 AND previous_state = 'rejected' AND next_state = 'draft' AND reason = 'corrected identity document number'`,
		reference); got != 1 {
		t.Fatalf("revision history rows = %d, want 1", got)
	}
}

func r6bAssertResubmitRerunsChecks(t *testing.T, s *testServer, reference string) {
	t.Helper()
	resubmitRec := submitDraft(t, s, tokenOwner, reference, 2, "")
	assertStatus(t, resubmitRec, http.StatusOK)
	resubmitted := decodeApp(t, resubmitRec)
	if resubmitted.State != StateSubmitted {
		t.Fatalf("resubmitted state = %q, want submitted", resubmitted.State)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM identity_record WHERE application = $1`, reference); got != 2 {
		t.Fatalf("identity reservations after resubmission = %d, want 2 rerun records", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM identity_record WHERE application = $1 AND revision = 1 AND state = 'rejected' AND number = '000000001'`,
		reference); got != 1 {
		t.Fatalf("prior rejected identity rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM identity_record WHERE application = $1 AND revision = 2 AND state = 'pending' AND number = '000000002'`,
		reference); got != 1 {
		t.Fatalf("rerun pending identity rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 0 {
		t.Fatalf("taxpayer rows before approval = %d, want 0", got)
	}
	if got := scalarInt(t, s.store, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 1 {
		t.Fatalf("sequence before approval = %d, want 1", got)
	}
	ownProfile := s.request(t, tokenOwner, http.MethodGet, "/api/v1/profile", "", "")
	assertStatus(t, ownProfile, http.StatusNotFound)
	lookup := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/taxpayers/000000012", "", "")
	assertStatus(t, lookup, http.StatusNotFound)
}

func TestReturnedAmendmentResubmitKeepsReservationAndRefusesOtherHolder(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	_ = approveIndividual(t, s)
	e2mForceReview(s)
	draft := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Returned Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)

	returned := s.request(t, tokenCheckerA, http.MethodPost, returnPath(draft.Reference),
		actionBody(t, 1, "correct address"), "")
	assertStatus(t, returned, http.StatusOK)
	if decodeApp(t, returned).State != StateReturned {
		t.Fatalf("returned state = %q", decodeApp(t, returned).State)
	}
	corrected := withAddress(individualWith("000000001", "Ada", "Lovelace"), "3 Corrected Road")
	revised := s.request(t, tokenOwner, http.MethodPost, revisePath(draft.Reference),
		mustJSON(t, map[string]any{"revision": 1, "reason": "corrected address", "profile": corrected}), "")
	assertStatus(t, revised, http.StatusOK)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 2, ""), http.StatusOK)

	competing := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "4 Competing Road"))
	conflict := submitDraft(t, s, tokenOwner, competing.Reference, 1, "")
	assertStatus(t, conflict, http.StatusConflict)
	if problem := decodeProblem(t, conflict); problem.Detail != "conflict" ||
		len(problem.Errors) != 1 || problem.Errors[0].Reason != maintenanceRequestOpenReason {
		t.Fatalf("competing amendment problem = %+v", problem)
	}
}

func TestReturnRequiresReasonAndCorrectionKeepsReservation(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)

	blank := s.request(t, tokenCheckerA, http.MethodPost, returnPath(draft.Reference),
		actionBody(t, 1, " "), "")
	assertStatus(t, blank, http.StatusUnprocessableEntity)
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, draft.Reference); got != StateSubmitted {
		t.Fatalf("state after blank return = %q, want submitted", got)
	}

	returnedRec := s.request(t, tokenCheckerA, http.MethodPost, returnPath(draft.Reference),
		actionBody(t, 1, "correct postal code"), "")
	assertStatus(t, returnedRec, http.StatusOK)
	if decodeApp(t, returnedRec).State != StateReturned {
		t.Fatalf("returned state = %q", decodeApp(t, returnedRec).State)
	}
	if got := scalarString(t, s.store, `SELECT state FROM identity_record WHERE application = $1 AND revision = 1`, draft.Reference); got != duplicateStatePending {
		t.Fatalf("reservation after return = %q, want pending", got)
	}

	corrected := individualWith("000000001", "Ada", "Lovelace")
	corrected["addresses"] = []any{
		map[string]any{
			"use": "physical", "first_line": "3 North Road", "locality": "Town",
			"region": "NORTH", "postal_code": "54321", "country": "HOME",
		},
	}
	reviseRec := s.request(t, tokenOwner, http.MethodPost, revisePath(draft.Reference),
		mustJSON(t, map[string]any{"revision": 1, "profile": corrected}), "")
	assertStatus(t, reviseRec, http.StatusOK)
	revised := decodeApp(t, reviseRec)
	if revised.State != StateDraft || revised.Revision != 2 {
		t.Fatalf("revised returned app = %+v", revised)
	}
	if got := scalarString(t, s.store, `SELECT state FROM identity_record WHERE application = $1`, draft.Reference); got != duplicateStatePending {
		t.Fatalf("reservation after revise = %q, want pending", got)
	}

	resubmit := submitDraft(t, s, tokenOwner, draft.Reference, 2, "")
	assertStatus(t, resubmit, http.StatusOK)
	if decodeApp(t, resubmit).State != StateSubmitted {
		t.Fatalf("resubmitted returned app = %+v", decodeApp(t, resubmit))
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM identity_record WHERE application = $1`, draft.Reference); got != 1 {
		t.Fatalf("identity reservations after returned resubmission = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT revision FROM identity_record WHERE application = $1 AND state = 'pending'`, draft.Reference); got != 2 {
		t.Fatalf("pending reservation revision = %d, want 2", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 0 {
		t.Fatalf("taxpayer rows = %d, want 0", got)
	}
}
