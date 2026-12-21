package registration

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/party"
)

func withAddress(profile map[string]any, firstLine string) map[string]any {
	profile["addresses"] = []any{
		map[string]any{
			"use":         "physical",
			"first_line":  firstLine,
			"locality":    "Town",
			"region":      "NORTH",
			"postal_code": "12345",
			"country":     "HOME",
		},
	}
	return profile
}

func approveIndividual(t *testing.T, s *testServer) Application {
	t.Helper()
	draft := createDraft(t, s, tokenOwner, "individual", "full",
		withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St"))
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeApp(t, rec)
}

func createAmendment(t *testing.T, s *testServer, profile map[string]any) party.Draft {
	t.Helper()
	return createDraft(t, s, tokenOwner, "individual", "profile_amendment", profile)
}

func TestR6dAddressAmendmentKeepsApprovedAddressUntilIndependentCompletion(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	e2mForceReview(s)
	if approved.Party == "" || approved.Taxpayer == nil {
		t.Fatalf("approved application = %+v", approved)
	}
	tin := approved.Taxpayer.TIN
	registeredOn := approved.Taxpayer.RegisteredOn

	amendment := r6dAssertProposalBeforeCompletion(t, s, approved, tin)
	r6dAssertCompletedAmendmentAndViews(t, s, approved, amendment, tin)
	r6dAssertAmendmentStorage(t, s, approved, amendment, tin, registeredOn)
}

func r6dAssertProposalBeforeCompletion(t *testing.T, s *testServer, approved Application, tin string) party.Draft {
	t.Helper()
	beforeRec := s.request(t, tokenOwner, http.MethodGet, "/api/v1/profile", "", "")
	assertStatus(t, beforeRec, http.StatusOK)
	before := decodeView(t, beforeRec)
	if before.Revision != 1 || len(before.Profile.Addresses) != 1 || *before.Profile.Addresses[0].FirstLine != "1 Main St" || before.Taxpayer.TIN != tin {
		t.Fatalf("approved profile before amendment = %+v", before)
	}

	proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 New Road")
	amendment := createAmendment(t, s, proposed)
	if amendment.Purpose != PurposeProfileAmendment || amendment.SubjectParty != approved.Party ||
		amendment.PriorPartyRevision != 1 || amendment.Office != approved.Office || amendment.Owner != "principal-owner" {
		t.Fatalf("amendment draft = %+v", amendment)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application WHERE reference = $1 AND purpose = 'profile_amendment' AND party_ref = $2 AND prior_party_revision = 1`, amendment.Reference, approved.Party); got != 1 {
		t.Fatalf("stored amendment proposal rows = %d, want 1", got)
	}

	stillApproved := decodeView(t, s.request(t, tokenOwner, http.MethodGet, "/api/v1/profile", "", ""))
	if stillApproved.Revision != 1 || *stillApproved.Profile.Addresses[0].FirstLine != "1 Main St" || stillApproved.Taxpayer.TIN != tin {
		t.Fatalf("proposal changed effective profile before completion: %+v", stillApproved)
	}

	submitRec := submitDraft(t, s, tokenOwner, amendment.Reference, 1, "")
	assertStatus(t, submitRec, http.StatusOK)
	if app := decodeApp(t, submitRec); app.State != StateSubmitted || app.Party != approved.Party || app.PriorPartyRevision != 1 {
		t.Fatalf("submitted amendment = %+v", app)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM identity_record`); got != 1 {
		t.Fatalf("identity records after amendment submission = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 1 {
		t.Fatalf("taxpayer rows after amendment submission = %d, want 1", got)
	}
	pending := decodeView(t, s.request(t, tokenOwner, http.MethodGet, "/api/v1/profile", "", ""))
	if pending.Revision != 1 || *pending.Profile.Addresses[0].FirstLine != "1 Main St" || pending.Taxpayer.TIN != tin {
		t.Fatalf("submitted amendment changed effective profile before approval: %+v", pending)
	}

	selfApprove := s.request(t, tokenOwner, http.MethodPost, approvePath(amendment.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, selfApprove, http.StatusForbidden)
	stillPending := decodeView(t, s.request(t, tokenOwner, http.MethodGet, "/api/v1/profile", "", ""))
	if stillPending.Revision != 1 || *stillPending.Profile.Addresses[0].FirstLine != "1 Main St" {
		t.Fatalf("self completion changed profile: %+v", stillPending)
	}
	return amendment
}

func r6dAssertCompletedAmendmentAndViews(t *testing.T, s *testServer, approved Application, amendment party.Draft, tin string) {
	t.Helper()
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	completed := decodeApp(t, approveRec)
	if completed.State != StateCompleted || completed.Party != approved.Party || completed.Taxpayer == nil || completed.Taxpayer.TIN != tin {
		t.Fatalf("completed amendment = %+v", completed)
	}

	afterRec := s.request(t, tokenOwner, http.MethodGet, "/api/v1/profile", "", "")
	assertStatus(t, afterRec, http.StatusOK)
	after := decodeView(t, afterRec)
	if after.Revision != 2 || len(after.Profile.Addresses) != 1 || *after.Profile.Addresses[0].FirstLine != "2 New Road" || after.Taxpayer.TIN != tin {
		t.Fatalf("effective profile after completion = %+v", after)
	}
	lookup := decodeView(t, s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/taxpayers/"+tin, "", ""))
	if lookup.Revision != 2 || *lookup.Profile.Addresses[0].FirstLine != "2 New Road" || lookup.Taxpayer.TIN != tin {
		t.Fatalf("lookup after completion = %+v", lookup)
	}
}

func r6dAssertAmendmentStorage(t *testing.T, s *testServer, approved Application, amendment party.Draft, tin, registeredOn string) {
	t.Helper()
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 1 {
		t.Fatalf("taxpayer rows after completion = %d, want 1", got)
	}
	if got := scalarString(t, s.store, `SELECT tin FROM taxpayer WHERE party = $1`, approved.Party); got != tin {
		t.Fatalf("TIN after completion = %q, want %q", got, tin)
	}
	if got := scalarString(t, s.store, `SELECT to_char(registered_on, 'YYYY-MM-DD') FROM taxpayer WHERE party = $1`, approved.Party); got != registeredOn {
		t.Fatalf("registration date after completion = %q, want %q", got, registeredOn)
	}
	if got := scalarInt(t, s.store, `SELECT next_serial FROM tin_sequence WHERE id = 1`); got != 2 {
		t.Fatalf("tin sequence after amendment = %d, want 2", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM identity_record`); got != 1 {
		t.Fatalf("identity records after amendment = %d, want 1", got)
	}
	if got := scalarString(t, s.store, `SELECT state FROM identity_record WHERE party = $1`, approved.Party); got != "active" {
		t.Fatalf("identity record state = %q, want active", got)
	}
	if got := scalarInt(t, s.store, `SELECT revision FROM party WHERE reference = $1`, approved.Party); got != 2 {
		t.Fatalf("party revision = %d, want 2", got)
	}
	if got := scalarString(t, s.store, `SELECT owner FROM party WHERE reference = $1`, approved.Party); got != "principal-owner" {
		t.Fatalf("party owner after amendment = %q", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_profile_version WHERE party = $1`, approved.Party); got != 2 {
		t.Fatalf("party profile versions = %d, want 2", got)
	}
	if got := scalarString(t, s.store, `SELECT profile->'addresses'->0->>'first_line' FROM party_profile_version WHERE party = $1 AND revision = 1`, approved.Party); got != "1 Main St" {
		t.Fatalf("stored first address = %q, want 1 Main St", got)
	}
	if got := scalarString(t, s.store, `SELECT profile->'addresses'->0->>'first_line' FROM party_profile_version WHERE party = $1 AND revision = 2`, approved.Party); got != "2 New Road" {
		t.Fatalf("stored amended address = %q, want 2 New Road", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_approved' AND previous_state = 'submitted' AND next_state = 'approved'`, amendment.Reference); got != 1 {
		t.Fatalf("amendment approval history rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE target = $1 AND action = 'registration_completed' AND previous_state = 'approved' AND next_state = 'completed'`, amendment.Reference); got != 1 {
		t.Fatalf("amendment completion history rows = %d, want 1", got)
	}
}

func TestR6dCompetingAmendmentsFromSameRevisionConflict(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	e2mForceReview(s)
	tin := approved.Taxpayer.TIN

	first := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 First Road"))
	second := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "3 Second Road"))
	if first.PriorPartyRevision != 1 || second.PriorPartyRevision != 1 {
		t.Fatalf("competing amendment bases = %d/%d, want 1/1", first.PriorPartyRevision, second.PriorPartyRevision)
	}
	assertStatus(t, submitDraft(t, s, tokenOwner, first.Reference, 1, ""), http.StatusOK)
	secondSubmit := submitDraft(t, s, tokenOwner, second.Reference, 1, "")
	assertStatus(t, secondSubmit, http.StatusConflict)
	if problem := decodeProblem(t, secondSubmit); problem.Detail != "conflict" ||
		len(problem.Errors) != 1 || problem.Errors[0].Reason != maintenanceRequestOpenReason {
		t.Fatalf("competing amendment submit problem = %+v", problem)
	}
	if !strings.Contains(secondSubmit.Body.String(), first.Reference) {
		t.Fatalf("competing amendment conflict did not reference open request: %s", secondSubmit.Body.String())
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, second.Reference); got != StateDraft {
		t.Fatalf("second amendment state = %q, want draft", got)
	}

	firstApprove := s.request(t, tokenCheckerA, http.MethodPost, approvePath(first.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, firstApprove, http.StatusOK)
	if got := scalarInt(t, s.store, `SELECT revision FROM party WHERE reference = $1`, approved.Party); got != 2 {
		t.Fatalf("party revision after first completion = %d, want 2", got)
	}

	staleSubmit := submitDraft(t, s, tokenOwner, second.Reference, 1, "")
	assertStatus(t, staleSubmit, http.StatusConflict)
	if problem := decodeProblem(t, staleSubmit); problem.Detail != "conflict" {
		t.Fatalf("stale competing amendment problem = %+v", problem)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, second.Reference); got != StateDraft {
		t.Fatalf("second amendment state after stale submit = %q, want draft", got)
	}
	after := decodeView(t, s.request(t, tokenOwner, http.MethodGet, "/api/v1/profile", "", ""))
	if after.Revision != 2 || *after.Profile.Addresses[0].FirstLine != "2 First Road" || after.Taxpayer.TIN != tin {
		t.Fatalf("profile after competing completion = %+v", after)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_profile_version WHERE party = $1`, approved.Party); got != 2 {
		t.Fatalf("profile versions after conflict = %d, want 2", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 1 {
		t.Fatalf("taxpayer rows after conflict = %d, want 1", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE action = 'refusal' AND target = $1 AND reason = 'conflict'`, second.Reference); got != 2 {
		t.Fatalf("competing amendment refusal audit rows = %d, want 2", got)
	}
}

func TestR6dIdentityChangeAndOwnershipTransferAreRefused(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)

	r6dAssertIdentityAmendmentRefusals(t, s)

	r6dAssertAmendmentReviseRefusals(t, s)

	otherBody := mustJSON(t, map[string]any{
		"kind": "individual", "purpose": PurposeProfileAmendment,
		"subject_party": approved.Party,
		"profile":       withAddress(individualWith("000000001", "Ada", "Lovelace"), "9 Other Road"),
	})
	assertStatus(t, s.request(t, tokenOther, http.MethodPost, "/api/v1/parties/drafts", otherBody, ""), http.StatusNotFound)

	ownerTransfer := mustJSON(t, map[string]any{
		"kind": "individual", "purpose": PurposeProfileAmendment, "owner": "principal-other",
		"profile": withAddress(individualWith("000000001", "Ada", "Lovelace"), "9 Other Road"),
	})
	transferRec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", ownerTransfer, "")
	assertStatus(t, transferRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, transferRec).Errors, "/owner"); !ok || issue.Reason != "not_allowed" {
		t.Fatalf("ownership transfer errors = %+v", decodeProblem(t, transferRec).Errors)
	}

	orgBody := mustJSON(t, map[string]any{
		"kind": "organisation", "purpose": PurposeProfileAmendment,
		"profile": validOrganisation(),
	})
	kindRec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", orgBody, "")
	assertStatus(t, kindRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, kindRec).Errors, "/kind"); !ok || issue.Reason != "not_allowed" {
		t.Fatalf("kind change errors = %+v", decodeProblem(t, kindRec).Errors)
	}

	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, "/api/v1/parties/drafts",
		createBody(t, "individual", PurposeProfileAmendment, withAddress(individualWith("000000001", "Ada", "Lovelace"), "4 Staff Road")), ""),
		http.StatusUnprocessableEntity)

	staleBody := mustJSON(t, map[string]any{
		"kind": "individual", "purpose": PurposeProfileAmendment, "prior_party_revision": 2,
		"profile": withAddress(individualWith("000000001", "Ada", "Lovelace"), "4 Staff Road"),
	})
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", staleBody, ""), http.StatusConflict)

	zeroBody := mustJSON(t, map[string]any{
		"kind": "individual", "purpose": PurposeProfileAmendment, "prior_party_revision": 0,
		"profile": withAddress(individualWith("000000001", "Ada", "Lovelace"), "4 Staff Road"),
	})
	zeroRec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", zeroBody, "")
	assertStatus(t, zeroRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, zeroRec).Errors, "/prior_party_revision"); !ok || issue.Reason != "invalid" {
		t.Fatalf("zero prior revision errors = %+v", decodeProblem(t, zeroRec).Errors)
	}
}

func r6dAssertIdentityAmendmentRefusals(t *testing.T, s *testServer) {
	t.Helper()
	cases := []struct {
		name    string
		mutate  func(map[string]any)
		pointer string
	}{
		{name: "birth date", mutate: func(p map[string]any) { p["birth_date"] = "1991-01-01" }, pointer: "/profile/birth_date"},
		{name: "document number", mutate: func(p map[string]any) {
			p["identity"] = map[string]any{"document_kind": "card", "issuing_country": "HOME", "document_number": "000000099"}
		}, pointer: "/profile/identity"},
		{name: "evidence", mutate: func(p map[string]any) { p["evidence"] = map[string]any{"reference": "PROOF99999"} }, pointer: "/profile/evidence"},
		{name: "nationality", mutate: func(p map[string]any) { p["nationality"] = "AWAY" }, pointer: "/profile/nationality"},
	}
	for _, tc := range cases {
		profile := individualWith("000000001", "Ada", "Lovelace")
		tc.mutate(profile)
		rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
			createBody(t, "individual", PurposeProfileAmendment, profile), "")
		assertStatus(t, rec, http.StatusUnprocessableEntity)
		problem := decodeProblem(t, rec)
		if issue, ok := findIssue(problem.Errors, tc.pointer); !ok || issue.Reason != "not_allowed" {
			t.Fatalf("%s amendment errors = %+v, want not_allowed at %s", tc.name, problem.Errors, tc.pointer)
		}
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_application WHERE purpose = 'profile_amendment'`); got != 0 {
		t.Fatalf("refused identity amendments stored = %d, want 0", got)
	}
}

func r6dAssertAmendmentReviseRefusals(t *testing.T, s *testServer) {
	t.Helper()
	valid := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 New Road"))
	changed := individualWith("000000009", "Ada", "Lovelace")
	registrationRevise := s.request(t, tokenOwner, http.MethodPost, revisePath(valid.Reference),
		mustJSON(t, map[string]any{"revision": 1, "profile": changed}), "")
	assertStatus(t, registrationRevise, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, registrationRevise).Errors, "/profile/identity"); !ok || issue.Reason != "not_allowed" {
		t.Fatalf("registration amendment revise errors = %+v", decodeProblem(t, registrationRevise).Errors)
	}
	partyRevise := s.request(t, tokenOwner, http.MethodPut, "/api/v1/parties/drafts/"+valid.Reference,
		mustJSON(t, map[string]any{"revision": 1, "profile": changed}), "")
	assertStatus(t, partyRevise, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, partyRevise).Errors, "/profile/identity"); !ok || issue.Reason != "not_allowed" {
		t.Fatalf("party amendment revise errors = %+v", decodeProblem(t, partyRevise).Errors)
	}
	if got := scalarInt(t, s.store, `SELECT revision FROM party_application WHERE reference = $1`, valid.Reference); got != 1 {
		t.Fatalf("revision after refused amendment revise = %d, want 1", got)
	}
}

func TestR6dAllowedEconomicAndContactAmendmentsKeepTINAndTrackCurrentRevision(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	e2mForceReview(s)
	tin := approved.Taxpayer.TIN

	first := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Economic Road"))
	profile := withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Economic Road")
	profile["contact"] = map[string]any{"email": "new@example.test", "phone": "+12345678"}
	profile["annual_turnover"] = "250000.00"
	profile["employee_count"] = 7
	profile["primary_sector"] = "4690"

	// Correct the amendment through the registration revision workflow before submission.
	revise := s.request(t, tokenOwner, http.MethodPost, revisePath(first.Reference),
		mustJSON(t, map[string]any{"revision": 1, "reason": "update contact and economic details", "profile": profile}), "")
	assertStatus(t, revise, http.StatusOK)
	if app := decodeApp(t, revise); app.Revision != 2 || app.State != StateDraft {
		t.Fatalf("revised amendment = %+v", app)
	}
	assertStatus(t, submitDraft(t, s, tokenOwner, first.Reference, 2, ""), http.StatusOK)
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(first.Reference), reviewApproveBody(t, 2), "")
	assertStatus(t, approveRec, http.StatusOK)
	completed := decodeApp(t, approveRec)
	if completed.Taxpayer == nil || completed.Taxpayer.TIN != tin {
		t.Fatalf("economic amendment taxpayer = %+v, want TIN %q", completed.Taxpayer, tin)
	}
	after := decodeView(t, s.request(t, tokenOwner, http.MethodGet, "/api/v1/profile", "", ""))
	if after.Revision != 2 || *after.Profile.Addresses[0].FirstLine != "2 Economic Road" ||
		after.Profile.Contact == nil || *after.Profile.Contact.Email != "new@example.test" ||
		after.Profile.AnnualTurnover == nil || after.Profile.AnnualTurnover.String() != "250000.00" ||
		after.Profile.EmployeeCount == nil || *after.Profile.EmployeeCount != 7 ||
		after.Profile.PrimarySector == nil || *after.Profile.PrimarySector != "4690" || after.Taxpayer.TIN != tin {
		t.Fatalf("economic amendment effective profile = %+v", after)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 1 {
		t.Fatalf("taxpayer rows after economic amendment = %d, want 1", got)
	}

	second := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "3 Later Road"))
	if second.PriorPartyRevision != 2 {
		t.Fatalf("second proposal prior revision = %d, want 2", second.PriorPartyRevision)
	}
	assertStatus(t, submitDraft(t, s, tokenOwner, second.Reference, 1, ""), http.StatusOK)
	secondApprove := s.request(t, tokenCheckerA, http.MethodPost, approvePath(second.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, secondApprove, http.StatusOK)
	finalView := decodeView(t, s.request(t, tokenOwner, http.MethodGet, "/api/v1/profile", "", ""))
	if finalView.Revision != 3 || *finalView.Profile.Addresses[0].FirstLine != "3 Later Road" || finalView.Taxpayer.TIN != tin {
		t.Fatalf("sequential amendment profile = %+v", finalView)
	}
}

func TestR6dAmendmentRejectionWithdrawalAndMissingProfilePaths(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	e2mForceReview(s)

	rejectedDraft := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Reject Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, rejectedDraft.Reference, 1, ""), http.StatusOK)
	rejectRec := s.request(t, tokenCheckerA, http.MethodPost, rejectPath(rejectedDraft.Reference),
		actionBody(t, 1, "address not acceptable"), "")
	assertStatus(t, rejectRec, http.StatusOK)
	if app := decodeApp(t, rejectRec); app.State != StateRejected {
		t.Fatalf("rejected amendment = %+v", app)
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, revisePath(rejectedDraft.Reference),
		mustJSON(t, map[string]any{"revision": 1, "reason": "use corrected address", "profile": withAddress(individualWith("000000001", "Ada", "Lovelace"), "4 Corrected Road")}), ""), http.StatusOK)
	assertStatus(t, submitDraft(t, s, tokenOwner, rejectedDraft.Reference, 2, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(rejectedDraft.Reference), reviewApproveBody(t, 2), ""), http.StatusOK)

	withdrawDraft := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "5 Withdraw Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, withdrawDraft.Reference, 1, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, withdrawPath(withdrawDraft.Reference),
		actionBody(t, 1, "no longer needed"), ""), http.StatusOK)
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, withdrawDraft.Reference); got != StateCancelled {
		t.Fatalf("withdrawn amendment state = %q, want cancelled", got)
	}

	// A proposal whose approved base is no longer current conflicts at submission.
	competing := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "6 Stale Road"))
	if got := scalarInt(t, s.store, `SELECT revision FROM party WHERE reference = $1`, approved.Party); got != 2 {
		t.Fatalf("party revision before stale proposal check = %d, want 2", got)
	}
	if _, err := s.store.Exec(t.Context(), `UPDATE party_application SET prior_party_revision = 1 WHERE reference = $1`, competing.Reference); err != nil {
		t.Fatalf("adjust proposal base: %v", err)
	}
	assertStatus(t, submitDraft(t, s, tokenOwner, competing.Reference, 1, ""), http.StatusConflict)

	// Missing targets and organisation amendment identity changes are refused.
	missingDraft := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "7 Missing Road"))
	if _, err := s.store.Exec(t.Context(), `UPDATE party_application SET party_ref = 'party-absent' WHERE reference = $1`, missingDraft.Reference); err != nil {
		t.Fatalf("point amendment at missing party: %v", err)
	}
	assertStatus(t, submitDraft(t, s, tokenOwner, missingDraft.Reference, 1, ""), http.StatusConflict)

	missingPartyDraft := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "8 Missing At Approve"))
	assertStatus(t, submitDraft(t, s, tokenOwner, missingPartyDraft.Reference, 1, ""), http.StatusOK)
	if _, err := s.store.Exec(t.Context(), `UPDATE party_application SET party_ref = 'party-absent' WHERE reference = $1`, missingPartyDraft.Reference); err != nil {
		t.Fatalf("point submitted amendment at missing party: %v", err)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(missingPartyDraft.Reference), reviewApproveBody(t, 1), ""), http.StatusConflict)
}
