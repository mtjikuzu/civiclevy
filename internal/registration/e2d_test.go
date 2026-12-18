package registration

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
)

func documentReplacementsPath(tin string) string {
	return "/api/v1/taxpayers/" + tin + "/document-replacements"
}

func documentReplacementDecisionPath(tin, reference, action string) string {
	return documentReplacementsPath(tin) + "/" + reference + "/" + action
}

func documentReplacementProposal(t *testing.T, eventType string, evidence []string,
	candidate map[string]any, reason string) string {
	t.Helper()
	body := map[string]any{
		"revision":  1,
		"candidate": candidate,
		"reason":    reason,
	}
	if eventType != "" {
		body["statutory_event"] = map[string]any{
			"type":                eventType,
			"evidence_references": evidence,
			"event_date":          fixedInstant.Format("2006-01-02"),
			"reason":              "documented statutory event",
		}
	}
	return mustJSON(t, body)
}

func documentCandidate(kind, issuer, number string) map[string]any {
	candidate := map[string]any{
		"document_kind":   kind,
		"issuing_country": issuer,
		"document_number": number,
	}
	if kind == "passport" {
		candidate["document_expiry"] = "2028-01-01"
	}
	return candidate
}

func e2dPassportProfile() map[string]any {
	profile := withAddress(individualWith("AB123456", "Ada", "Lovelace"), "1 Main St")
	profile["identity"] = map[string]any{
		"document_kind":   "passport",
		"issuing_country": "AWAY",
		"document_number": "AB123456",
		"document_expiry": "2028-01-01",
	}
	return profile
}

func e2dApproveProfile(t *testing.T, s *testServer, token string, profile map[string]any) Application {
	t.Helper()
	draft := createDraft(t, s, token, "individual", purposeFull, profile)
	assertStatus(t, submitDraft(t, s, token, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.State != StateCompleted || app.Party == "" || app.Taxpayer == nil {
		t.Fatalf("approved profile application = %+v", app)
	}
	return app
}

func decodeDocumentReplacementRequest(t *testing.T, rec *httptest.ResponseRecorder) DocumentReplacementRequest {
	t.Helper()
	var req DocumentReplacementRequest
	if err := json.Unmarshal(rec.Body.Bytes(), &req); err != nil {
		t.Fatalf("decode document replacement body %q: %v", rec.Body.String(), err)
	}
	return req
}

func TestReplacementDocument_OneDigitChangeWithoutCorrectionEventFails(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	tin := approved.Taxpayer.TIN
	body := documentReplacementProposal(t, "", nil,
		documentCandidate("card", "HOME", "000000002"), "one digit correction")
	rec := s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath(tin), body, "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	problem := decodeProblem(t, rec)
	if issue, ok := findIssue(problem.Errors, "/statutory_event"); !ok || issue.Reason != "missing" {
		t.Fatalf("missing statutory event errors = %+v", problem.Errors)
	}
	if got := scalarString(t, s.store,
		`SELECT number FROM identity_record WHERE party = $1 AND state = 'active'`, approved.Party); got != "000000001" {
		t.Fatalf("active document after refusal = %q, want 000000001", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM identity_record WHERE party = $1 AND state = 'archived'`, approved.Party); got != 0 {
		t.Fatalf("archived documents after refusal = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM identity_record WHERE party = $1 AND number = '000000002'`, approved.Party); got != 0 {
		t.Fatalf("candidate rows after refusal = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM document_replacement_request WHERE party = $1`, approved.Party); got != 0 {
		t.Fatalf("replacement requests after refusal = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = $1 AND actor = 'principal-maker-a' AND reason = 'missing'`,
		ActionReplacementValidationFailed); got == 0 {
		t.Fatal("validation failure was not audited")
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND target = $1`,
		refusalTargetDocumentReplacement); got == 0 {
		t.Fatal("refusal was not audited")
	}

	// Ordinary identifier edits through the profile amendment path still fail
	// and cannot change the verified key.
	ordinary := individualWith("000000002", "Ada", "Lovelace")
	ordinaryRec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createBody(t, "individual", PurposeProfileAmendment, ordinary), "")
	assertStatus(t, ordinaryRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, ordinaryRec).Errors, "/profile/identity"); !ok || issue.Reason != "not_allowed" {
		t.Fatalf("ordinary identifier edit errors = %+v", decodeProblem(t, ordinaryRec).Errors)
	}
	if got := scalarString(t, s.store,
		`SELECT number FROM identity_record WHERE party = $1 AND state = 'active'`, approved.Party); got != "000000001" {
		t.Fatalf("ordinary edit changed active document = %q", got)
	}
}

func TestReplacementDocument_DocumentedCitizenshipChangeSwapsAfterScreeningAndReview(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := e2dApproveProfile(t, s, tokenOwner, e2dPassportProfile())
	tin := approved.Taxpayer.TIN
	body := documentReplacementProposal(t, StatutoryEventCitizenshipChange, []string{"CITIZEN12345"},
		documentCandidate("card", "HOME", "000000002"), "documented citizenship change")
	rec := s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath(tin), body, "")
	assertStatus(t, rec, http.StatusOK)
	request := decodeDocumentReplacementRequest(t, rec)
	if request.DecisionState != DocumentReplacementPending || request.Party != approved.Party ||
		request.TIN != tin || request.PreviousDocument.DocumentKind != "passport" ||
		request.PreviousDocument.Number != "AB123456" ||
		request.CandidateDocument.DocumentKind != "card" ||
		request.CandidateDocument.Number != "000000002" ||
		request.StatutoryEvent.Type != StatutoryEventCitizenshipChange ||
		len(request.StatutoryEvent.EvidenceReferences) != 1 ||
		request.StatutoryEvent.EvidenceReferences[0] != "CITIZEN12345" ||
		request.Screening.Outcome != ReplacementScreeningClear ||
		request.IdentityCheck.Outcome != CheckOutcomePassed ||
		request.SwappedIdentity != "" || request.ArchivedIdentity != "" {
		t.Fatalf("pending replacement request = %+v", request)
	}
	// A pending request leaves the original passport current and active.
	if got := scalarString(t, s.store,
		`SELECT number FROM identity_record WHERE party = $1 AND state = 'active'`, approved.Party); got != "AB123456" {
		t.Fatalf("active document while pending = %q, want AB123456", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM identity_record WHERE party = $1 AND state = 'archived'`, approved.Party); got != 0 {
		t.Fatalf("archived documents while pending = %d, want 0", got)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM identity_record WHERE party = $1 AND number = '000000002'`, approved.Party); got != duplicate.StatePending {
		t.Fatalf("candidate reservation state while pending = %q, want pending", got)
	}

	approveRec := s.request(t, tokenCheckerA, http.MethodPost,
		documentReplacementDecisionPath(tin, request.Reference, "approve"),
		actionBody(t, 1, "screening clear and citizenship evidence reviewed"), "")
	assertStatus(t, approveRec, http.StatusOK)
	decided := decodeDocumentReplacementRequest(t, approveRec)
	if decided.DecisionState != DocumentReplacementApproved ||
		decided.DecidedBy != "principal-checker-a" ||
		decided.Screening.Outcome != ReplacementScreeningClear ||
		decided.IdentityCheck.Outcome != CheckOutcomePassed ||
		decided.SwappedIdentity == "" || decided.ArchivedIdentity == "" {
		t.Fatalf("approved replacement request = %+v", decided)
	}
	if got := scalarString(t, s.store,
		`SELECT number FROM identity_record WHERE party = $1 AND state = 'active'`, approved.Party); got != "000000002" {
		t.Fatalf("active document after approval = %q, want 000000002", got)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM identity_record WHERE party = $1 AND number = 'AB123456'`, approved.Party); got != duplicate.StateArchived {
		t.Fatalf("previous passport state after approval = %q, want archived", got)
	}
	if got := scalarString(t, s.store,
		`SELECT number FROM identity_record WHERE reference = $1 AND state = 'active'`,
		decided.SwappedIdentity); got != "000000002" {
		t.Fatalf("swapped identity number = %q", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM identity_record WHERE party = $1 AND state = 'active'`, approved.Party); got != 1 {
		t.Fatalf("active identities after swap = %d, want 1", got)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->'identity'->>'document_number' FROM party_profile_version WHERE party = $1 ORDER BY revision DESC LIMIT 1`,
		approved.Party); got != "000000002" {
		t.Fatalf("current profile identity after swap = %q, want 000000002", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM statutory_event WHERE party = $1 AND cardinality(evidence_references) > 0 AND authenticated_by = 'principal-maker-a'`,
		approved.Party); got != 1 {
		t.Fatalf("persisted statutory event rows = %d, want 1", got)
	}
	for _, action := range []string{
		ActionReplacementRequested, ActionReplacementScreened, ActionReplacementIdentityChecked,
		ActionReplacementApproved, ActionReplacementKeySwapped,
	} {
		if got := scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE action = $1`, action); got == 0 {
			t.Fatalf("audit action %q missing", action)
		}
		if got := scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE action = $1`, action); got == 0 {
			t.Fatalf("history action %q missing", action)
		}
	}

	// The archived passport key remains searchable for duplicate screening.
	_, err := s.dupSvc.CheckEntry(t.Context(), duplicate.EntryCommand{
		Application: "new-application", Subject: duplicate.Subject{
			Kind: duplicate.KindIndividual, Issuer: "AWAY", DocumentKind: "passport",
			Number: "AB123456", OfficialName: "Different Person", BirthDate: "1982-02-02", Locality: "Town",
		},
		Actor: "principal-maker-a", Office: "A", RequestID: "req-archived-check",
	})
	if !errors.Is(err, duplicate.ErrDuplicateIdentity) {
		t.Fatalf("archived passport duplicate screening error = %v, want ErrDuplicateIdentity", err)
	}
}

func TestReplacementDocument_GuardsRejectUnauthenticatedAndMissingEvidence(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	tin := approved.Taxpayer.TIN
	body := documentReplacementProposal(t, StatutoryEventCivilRegistryCorrection, []string{"CORRECTION123"},
		documentCandidate("card", "HOME", "000000002"), "correction")
	assertStatus(t, s.request(t, "", http.MethodPost, documentReplacementsPath(tin), body, ""), http.StatusUnauthorized)

	missingEvidence := documentReplacementProposal(t, StatutoryEventCivilRegistryCorrection, nil,
		documentCandidate("card", "HOME", "000000002"), "correction")
	rec := s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath(tin), missingEvidence, "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, rec).Errors, "/statutory_event/evidence_references"); !ok || issue.Reason != "missing" {
		t.Fatalf("missing evidence errors = %+v", decodeProblem(t, rec).Errors)
	}
	if got := scalarString(t, s.store,
		`SELECT number FROM identity_record WHERE party = $1 AND state = 'active'`, approved.Party); got != "000000001" {
		t.Fatalf("active document after missing evidence = %q", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM statutory_event WHERE party = $1`, approved.Party); got != 0 {
		t.Fatalf("statutory events after missing evidence = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = $1 AND reason = 'missing'`,
		ActionReplacementValidationFailed); got == 0 {
		t.Fatal("missing evidence validation failure was not audited")
	}

	revision := 1
	_, err := s.svc.RequestDocumentReplacement(t.Context(), auth.Principal{}, "req-empty-actor", tin,
		DocumentReplacementProposalRequest{Revision: &revision})
	if !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("unauthenticated service request error = %v, want forbidden", err)
	}
}

func TestReplacementDocument_DuplicateScreeningHitPreventsSwap(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	primary := approveIndividual(t, s)
	otherProfile := withAddress(individualWith("000000002", "Eli", "Edge"), "2 Other Road")
	s.addCivilRecord("000000002", "Eli Edge")
	e2dApproveProfile(t, s, tokenOther, otherProfile)
	tin := primary.Taxpayer.TIN
	body := documentReplacementProposal(t, StatutoryEventCivilRegistryCorrection, []string{"CORRECTION123"},
		documentCandidate("card", "HOME", "000000002"), "correction")
	rec := s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath(tin), body, "")
	assertStatus(t, rec, http.StatusConflict)
	if got := scalarString(t, s.store,
		`SELECT number FROM identity_record WHERE party = $1 AND state = 'active'`, primary.Party); got != "000000001" {
		t.Fatalf("active document after duplicate hit = %q, want 000000001", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM identity_record WHERE party = $1 AND state = 'archived'`, primary.Party); got != 0 {
		t.Fatalf("archived documents after duplicate hit = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM document_replacement_request WHERE party = $1`, primary.Party); got != 0 {
		t.Fatalf("replacement requests after duplicate hit = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = $1 AND outcome = 'failed' AND reason = 'duplicate_identity'`,
		ActionReplacementScreened); got == 0 {
		t.Fatal("duplicate screening hit was not audited")
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND target = $1`,
		refusalTargetDocumentReplacement); got == 0 {
		t.Fatal("duplicate refusal was not audited")
	}
}

func TestReplacementDocument_SelfApprovalRejectedAndPendingLeavesOriginalKey(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	tin := approved.Taxpayer.TIN
	body := documentReplacementProposal(t, StatutoryEventCivilRegistryCorrection, []string{"CORRECTION123"},
		documentCandidate("card", "HOME", "000000002"), "correction")
	propose := s.request(t, tokenMakerCheckerA, http.MethodPost, documentReplacementsPath(tin), body, "")
	assertStatus(t, propose, http.StatusOK)
	request := decodeDocumentReplacementRequest(t, propose)
	self := s.request(t, tokenMakerCheckerA, http.MethodPost,
		documentReplacementDecisionPath(tin, request.Reference, "approve"),
		actionBody(t, 1, "self approval"), "")
	assertStatus(t, self, http.StatusForbidden)
	if got := scalarString(t, s.store,
		`SELECT decision_state FROM document_replacement_request WHERE reference = $1`, request.Reference); got != DocumentReplacementPending {
		t.Fatalf("request state after self approval = %q, want pending", got)
	}
	if got := scalarString(t, s.store,
		`SELECT number FROM identity_record WHERE party = $1 AND state = 'active'`, approved.Party); got != "000000001" {
		t.Fatalf("active document after self approval = %q", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM identity_record WHERE party = $1 AND state = 'archived'`, approved.Party); got != 0 {
		t.Fatalf("archived documents after self approval = %d, want 0", got)
	}
	makerOnly := s.request(t, tokenMakerA, http.MethodPost,
		documentReplacementDecisionPath(tin, request.Reference, "approve"),
		actionBody(t, 1, "maker cannot approve"), "")
	assertStatus(t, makerOnly, http.StatusForbidden)
	if got := scalarString(t, s.store,
		`SELECT number FROM identity_record WHERE party = $1 AND state = 'active'`, approved.Party); got != "000000001" {
		t.Fatalf("active document after unauthorized approval = %q", got)
	}
}

func TestReplacementDocument_RejectionReleasesCandidateAndKeepsOriginalKey(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	tin := approved.Taxpayer.TIN
	body := documentReplacementProposal(t, StatutoryEventCivilRegistryCorrection, []string{"CORRECTION123"},
		documentCandidate("card", "HOME", "000000002"), "correction")
	propose := s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath(tin), body, "")
	assertStatus(t, propose, http.StatusOK)
	request := decodeDocumentReplacementRequest(t, propose)
	reject := s.request(t, tokenCheckerA, http.MethodPost,
		documentReplacementDecisionPath(tin, request.Reference, "reject"),
		actionBody(t, 1, "evidence insufficient"), "")
	assertStatus(t, reject, http.StatusOK)
	decided := decodeDocumentReplacementRequest(t, reject)
	if decided.DecisionState != DocumentReplacementRejected ||
		decided.DecidedBy != "principal-checker-a" ||
		decided.DecisionReason != "evidence insufficient" ||
		decided.SwappedIdentity != "" || decided.ArchivedIdentity != "" {
		t.Fatalf("rejected replacement request = %+v", decided)
	}
	if got := scalarString(t, s.store,
		`SELECT number FROM identity_record WHERE party = $1 AND state = 'active'`, approved.Party); got != "000000001" {
		t.Fatalf("active document after rejection = %q", got)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM identity_record WHERE party = $1 AND number = '000000002'`, approved.Party); got != duplicate.StateReleased {
		t.Fatalf("candidate state after rejection = %q, want released", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = $1`,
		ActionReplacementRejected); got == 0 {
		t.Fatal("rejection was not audited")
	}
	retry := s.request(t, tokenCheckerA, http.MethodPost,
		documentReplacementDecisionPath(tin, request.Reference, "approve"),
		actionBody(t, 1, "late approval"), "")
	assertStatus(t, retry, http.StatusConflict)
}

func TestReplacementDocument_ApprovalRerunsIdentityCheckAndDoesNotSwapOnFailure(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	tin := approved.Taxpayer.TIN
	body := documentReplacementProposal(t, StatutoryEventCivilRegistryCorrection, []string{"CORRECTION123"},
		documentCandidate("card", "HOME", "000000002"), "correction")
	propose := s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath(tin), body, "")
	assertStatus(t, propose, http.StatusOK)
	request := decodeDocumentReplacementRequest(t, propose)
	sim := s.svc.simulations[civil]
	sim.match = func(map[string]string) bool { return false }
	s.svc.simulations[civil] = sim
	failed := s.request(t, tokenCheckerA, http.MethodPost,
		documentReplacementDecisionPath(tin, request.Reference, "approve"),
		actionBody(t, 1, "rerun identity check"), "")
	assertStatus(t, failed, http.StatusConflict)
	if got := scalarString(t, s.store,
		`SELECT number FROM identity_record WHERE party = $1 AND state = 'active'`, approved.Party); got != "000000001" {
		t.Fatalf("active document after failed identity check = %q", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM identity_record WHERE party = $1 AND state = 'archived'`, approved.Party); got != 0 {
		t.Fatalf("archived documents after failed identity check = %d, want 0", got)
	}
	if got := scalarString(t, s.store,
		`SELECT decision_state || ':' || identity_outcome FROM document_replacement_request WHERE reference = $1`,
		request.Reference); got != DocumentReplacementPending+":"+CheckOutcomeFailed {
		t.Fatalf("request after failed identity check = %q", got)
	}
}

func TestReplacementDocument_ValidationListingAndRoleEdges(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	tin := approved.Taxpayer.TIN
	validBody := documentReplacementProposal(t, StatutoryEventCivilRegistryCorrection, []string{"CORRECTION123"},
		documentCandidate("card", "HOME", "000000002"), "correction")

	assertStatus(t, s.request(t, "", http.MethodGet, documentReplacementsPath(tin), "", ""), http.StatusUnauthorized)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodGet, documentReplacementsPath("123"), "", ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodGet, documentReplacementsPath(tin), "", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, documentReplacementsPath(tin), "", ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerB, http.MethodGet, documentReplacementsPath(tin), "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOther, http.MethodGet, documentReplacementsPath(tin), "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath("123"), validBody, ""), http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, documentReplacementsPath(tin), validBody, ""), http.StatusForbidden)

	staleBody := mustJSON(t, map[string]any{
		"revision": 2,
		"statutory_event": map[string]any{
			"type": StatutoryEventCivilRegistryCorrection, "evidence_references": []string{"CORRECTION123"},
		},
		"candidate": documentCandidate("card", "HOME", "000000002"),
	})
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath(tin), staleBody, ""), http.StatusConflict)
	zeroRevision := mustJSON(t, map[string]any{
		"revision": 0,
		"statutory_event": map[string]any{
			"type": StatutoryEventCivilRegistryCorrection, "evidence_references": []string{"CORRECTION123"},
		},
		"candidate": documentCandidate("card", "HOME", "000000002"),
	})
	zeroRec := s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath(tin), zeroRevision, "")
	assertStatus(t, zeroRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, zeroRec).Errors, "/revision"); !ok || issue.Reason != "invalid" {
		t.Fatalf("zero revision errors = %+v", decodeProblem(t, zeroRec).Errors)
	}

	unknownEvent := documentReplacementProposal(t, "ordinary_edit", []string{"CORRECTION123"},
		documentCandidate("card", "HOME", "000000002"), "ordinary edit")
	eventRec := s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath(tin), unknownEvent, "")
	assertStatus(t, eventRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, eventRec).Errors, "/statutory_event/type"); !ok || issue.Reason != "unknown_code" {
		t.Fatalf("unknown event errors = %+v", decodeProblem(t, eventRec).Errors)
	}
	badEvidence := documentReplacementProposal(t, StatutoryEventCivilRegistryCorrection, []string{"SHORT"},
		documentCandidate("card", "HOME", "000000002"), "bad evidence")
	evidenceRec := s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath(tin), badEvidence, "")
	assertStatus(t, evidenceRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, evidenceRec).Errors, "/statutory_event/evidence_references"); !ok || issue.Reason != "invalid_format" {
		t.Fatalf("invalid evidence errors = %+v", decodeProblem(t, evidenceRec).Errors)
	}
	futureEvent := mustJSON(t, map[string]any{
		"revision": 1,
		"statutory_event": map[string]any{
			"type": StatutoryEventCitizenshipChange, "evidence_references": []string{"CITIZEN12345"},
			"event_date": "2026-12-16",
		},
		"candidate": documentCandidate("passport", "AWAY", "AB123456"),
	})
	futureRec := s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath(tin), futureEvent, "")
	assertStatus(t, futureRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, futureRec).Errors, "/statutory_event/event_date"); !ok || issue.Reason != "future_date" {
		t.Fatalf("future event errors = %+v", decodeProblem(t, futureRec).Errors)
	}
	noCandidate := mustJSON(t, map[string]any{
		"revision": 1,
		"statutory_event": map[string]any{
			"type": StatutoryEventCivilRegistryCorrection, "evidence_references": []string{"CORRECTION123"},
		},
	})
	candidateRec := s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath(tin), noCandidate, "")
	assertStatus(t, candidateRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, candidateRec).Errors, "/candidate"); !ok || issue.Reason != "missing" {
		t.Fatalf("missing candidate errors = %+v", decodeProblem(t, candidateRec).Errors)
	}
	expiredPassport := documentCandidate("passport", "AWAY", "AB123456")
	expiredPassport["document_expiry"] = "2020-01-01"
	expiredBody := documentReplacementProposal(t, StatutoryEventPassportRenewal, []string{"RENEWAL12345"},
		expiredPassport, "expired passport")
	expiredRec := s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath(tin), expiredBody, "")
	assertStatus(t, expiredRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, expiredRec).Errors, "/profile/identity/document_expiry"); !ok || issue.Reason != "expired" {
		t.Fatalf("expired candidate errors = %+v", decodeProblem(t, expiredRec).Errors)
	}
	sameKeyBody := documentReplacementProposal(t, StatutoryEventCivilRegistryCorrection, []string{"CORRECTION123"},
		documentCandidate("card", "HOME", "000000001"), "same key")
	sameRec := s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath(tin), sameKeyBody, "")
	assertStatus(t, sameRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, sameRec).Errors, "/candidate"); !ok || issue.Reason != "not_allowed" {
		t.Fatalf("same key errors = %+v", decodeProblem(t, sameRec).Errors)
	}

	orgDraft := createDraft(t, s, tokenOwner, "organisation", purposeFull, validOrganisation())
	assertStatus(t, submitDraft(t, s, tokenOwner, orgDraft.Reference, 1, ""), http.StatusOK)
	orgRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(orgDraft.Reference), approveBody(t, 1), "")
	assertStatus(t, orgRec, http.StatusOK)
	orgTin := decodeApp(t, orgRec).Taxpayer.TIN
	orgReplacement := s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath(orgTin), validBody, "")
	assertStatus(t, orgReplacement, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, orgReplacement).Errors, "/kind"); !ok || issue.Reason != "not_allowed" {
		t.Fatalf("organisation replacement errors = %+v", decodeProblem(t, orgReplacement).Errors)
	}

	propose := s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath(tin), validBody, "")
	assertStatus(t, propose, http.StatusOK)
	request := decodeDocumentReplacementRequest(t, propose)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath(tin), validBody, ""), http.StatusConflict)
	missingReason := s.request(t, tokenCheckerA, http.MethodPost,
		documentReplacementDecisionPath(tin, request.Reference, "approve"), mustJSON(t, map[string]any{"revision": 1}), "")
	assertStatus(t, missingReason, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, missingReason).Errors, "/reason"); !ok || issue.Reason != "missing" {
		t.Fatalf("missing reason errors = %+v", decodeProblem(t, missingReason).Errors)
	}
	zeroDecision := s.request(t, tokenCheckerA, http.MethodPost,
		documentReplacementDecisionPath(tin, request.Reference, "approve"), mustJSON(t, map[string]any{"revision": 0, "reason": "check"}), "")
	assertStatus(t, zeroDecision, http.StatusUnprocessableEntity)
	staleDecision := s.request(t, tokenCheckerA, http.MethodPost,
		documentReplacementDecisionPath(tin, request.Reference, "approve"), actionBody(t, 2, "check"), "")
	assertStatus(t, staleDecision, http.StatusConflict)
	wrongTinDecision := s.request(t, tokenCheckerA, http.MethodPost,
		documentReplacementDecisionPath(orgTin, request.Reference, "approve"), actionBody(t, 1, "check"), "")
	assertStatus(t, wrongTinDecision, http.StatusNotFound)
	reject := s.request(t, tokenCheckerA, http.MethodPost,
		documentReplacementDecisionPath(tin, request.Reference, "reject"), actionBody(t, 1, "invalid evidence"), "")
	assertStatus(t, reject, http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		documentReplacementDecisionPath(tin, request.Reference, "reject"), actionBody(t, 1, "again"), ""), http.StatusConflict)
	listRec := s.request(t, tokenMakerA, http.MethodGet, documentReplacementsPath(tin), "", "")
	assertStatus(t, listRec, http.StatusOK)
	var list []DocumentReplacementRequest
	if err := json.Unmarshal(listRec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(list) != 1 || list[0].Reference != request.Reference || list[0].DecisionState != DocumentReplacementRejected {
		t.Fatalf("replacement list = %+v", list)
	}
}

func TestReplacementDocument_FailureAtomicityRollsBackSwapAndArchive(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	tin := approved.Taxpayer.TIN
	body := documentReplacementProposal(t, StatutoryEventCivilRegistryCorrection, []string{"CORRECTION123"},
		documentCandidate("card", "HOME", "000000002"), "correction")
	propose := s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath(tin), body, "")
	assertStatus(t, propose, http.StatusOK)
	request := decodeDocumentReplacementRequest(t, propose)
	installTriggerFailure(t, s.store, "fail_replacement_swap", ActionReplacementKeySwapped)
	failed := s.request(t, tokenCheckerA, http.MethodPost,
		documentReplacementDecisionPath(tin, request.Reference, "approve"),
		actionBody(t, 1, "approval should roll back"), "")
	assertStatus(t, failed, http.StatusInternalServerError)
	if got := scalarString(t, s.store,
		`SELECT number FROM identity_record WHERE party = $1 AND state = 'active'`, approved.Party); got != "000000001" {
		t.Fatalf("active document after failed swap = %q", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM identity_record WHERE party = $1 AND state = 'archived'`, approved.Party); got != 0 {
		t.Fatalf("archived documents after failed swap = %d, want 0", got)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM identity_record WHERE party = $1 AND number = '000000002'`, approved.Party); got != duplicate.StatePending {
		t.Fatalf("candidate state after failed swap = %q, want pending", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT revision FROM party WHERE reference = $1`, approved.Party); got != 1 {
		t.Fatalf("party revision after failed swap = %d, want 1", got)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->'identity'->>'document_number' FROM party_profile_version WHERE party = $1 ORDER BY revision DESC LIMIT 1`,
		approved.Party); got != "000000001" {
		t.Fatalf("profile identity after failed swap = %q", got)
	}
	if got := scalarString(t, s.store,
		`SELECT decision_state FROM document_replacement_request WHERE reference = $1`, request.Reference); got != DocumentReplacementPending {
		t.Fatalf("request state after failed swap = %q, want pending", got)
	}
}
