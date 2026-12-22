package registration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const (
	e2fWalkInBankToken  = "BANKWALK0001"
	e2fSharedBankToken  = "BANKSHARED01"
	e2fBankConfirmToken = "BANKCONFIRM01"
	e2fDigitalMandate   = "MANDATE00001"
)

func allowBankTokenForProof(t *testing.T, s *testServer, token, proof string) {
	t.Helper()
	sim := s.svc.simulations[bank]
	previous := sim.match
	sim.match = func(fields map[string]string) bool {
		if fields["bank_token"] == token {
			return fields["subject_evidence_token"] == proof
		}
		if previous != nil {
			return previous(fields)
		}
		return false
	}
	s.svc.simulations[bank] = sim
}

func createAssistedAmendment(t *testing.T, s *testServer, partyRef string, profile map[string]any) party.Draft {
	t.Helper()
	body := mustJSON(t, map[string]any{
		"kind": "individual", "purpose": PurposeProfileAmendment,
		"subject_party": partyRef, "profile": profile,
	})
	rec := s.request(t, tokenMakerA, http.MethodPost, "/api/v1/parties/drafts", body, "")
	assertStatus(t, rec, http.StatusCreated)
	var draft party.Draft
	if err := json.Unmarshal(rec.Body.Bytes(), &draft); err != nil {
		t.Fatalf("decode assisted amendment draft: %v", err)
	}
	if draft.Source != sourceAssisted || draft.Owner != "" || draft.SubjectParty != partyRef {
		t.Fatalf("assisted amendment draft = %+v", draft)
	}
	return draft
}

func walkInPayload(identity, poa []string, digital bool, digitalRef string) map[string]any {
	payload := map[string]any{
		"identity_evidence_references": identity,
		"power_of_attorney_references": poa,
	}
	if digital {
		payload["digital_bank_authority"] = true
	}
	if digitalRef != "" {
		payload["digital_bank_authority_reference"] = digitalRef
	}
	return payload
}

func walkInSubmitBody(t *testing.T, walkIn, extra map[string]any) string {
	t.Helper()
	body := map[string]any{"revision": 1}
	if walkIn != nil {
		body["walk_in"] = walkIn
	}
	for key, value := range extra {
		body[key] = value
	}
	return mustJSON(t, body)
}

func makerPrincipal() auth.Principal {
	return auth.Principal{
		ID: "principal-maker-a", Roles: []auth.Role{auth.RoleMaker},
		Office: auth.Office("A"), Offices: []auth.Office{"A"},
	}
}

func assertE2fDraftUnchanged(t *testing.T, s *testServer, reference, partyRef string) {
	t.Helper()
	const oldBank = "BANKREF12345"
	if got := scalarString(t, s.store,
		`SELECT state FROM party_application WHERE reference = $1`, reference); got != StateDraft {
		t.Fatalf("refused proposal state = %q, want draft", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT revision FROM party_application WHERE reference = $1`, reference); got != 1 {
		t.Fatalf("refused proposal revision = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_profile_version WHERE party = $1`, partyRef); got != 1 {
		t.Fatalf("profile versions after refusal = %d, want 1", got)
	}
	if got := effectiveBank(t, s, partyRef, 1); got != oldBank {
		t.Fatalf("effective bank after refusal = %q, want %q", got, oldBank)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_submitted'`,
		reference); got != 0 {
		t.Fatalf("submission history after refusal = %d, want 0", got)
	}
}

func assertE2fRefusalProblem(t *testing.T, body []byte, status int, pointer, reason string) {
	t.Helper()
	var problem struct {
		Status int `json:"status"`
		Errors []struct {
			Pointer string `json:"pointer"`
			Reason  string `json:"reason"`
			Detail  string `json:"detail"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &problem); err != nil {
		t.Fatalf("decode problem %q: %v", string(body), err)
	}
	if problem.Status != status {
		t.Fatalf("problem status = %d, want %d", problem.Status, status)
	}
	for _, issue := range problem.Errors {
		if issue.Pointer == pointer && issue.Reason == reason && strings.TrimSpace(issue.Detail) != "" {
			return
		}
	}
	t.Fatalf("problem %s has no clear %s=%s issue", string(body), pointer, reason)
}

func TestE2fCase1WalkInRepresentativeWithoutDigitalBankAuthorityRefused(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	proposed["bank_reference"] = e2fWalkInBankToken
	amendment := createAssistedAmendment(t, s, approved.Party, proposed)

	body := walkInSubmitBody(t, walkInPayload(
		[]string{"REPIDENT001", "REPIDENT002"}, []string{"POA12345678"}, false, ""),
		map[string]any{"step_up_proof": "step-up-proof-123", "evidence_references": []string{"BANKPROOF12345"}})
	rec := s.request(t, tokenMakerA, http.MethodPost, submitPath(amendment.Reference), body, "")
	assertStatus(t, rec, http.StatusForbidden)
	assertE2fRefusalProblem(t, rec.Body.Bytes(), http.StatusForbidden,
		"/profile/bank_reference", reasonDigitalBankAuthority)
	assertE2fDraftUnchanged(t, s, amendment.Reference, approved.Party)
	assertE2fNoAuthorityRows(t, s, amendment.Reference)

	second := createAssistedAmendment(t, s, approved.Party, proposed)
	_, err := s.svc.Submit(t.Context(), makerPrincipal(), "req-e2f-domain", second.Reference, SubmitRequest{
		Revision: intPointer(1),
		WalkIn: &WalkInRepresentative{
			IdentityEvidenceReferences: []string{"REPIDENT001", "REPIDENT002"},
			PowerOfAttorneyReferences:  []string{"POA12345678"},
		},
	})
	if !errors.Is(err, ErrWalkInBankAuthority) || !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("walk-in bank edit error = %v, want ErrWalkInBankAuthority/forbidden", err)
	}
	assertE2fDraftUnchanged(t, s, second.Reference, approved.Party)
	assertE2fNoAuthorityRows(t, s, second.Reference)
}

func assertE2fNoAuthorityRows(t *testing.T, s *testServer, reference string) {
	t.Helper()
	for _, table := range []string{"walk_in_authority", "shared_bank_request", "risk_signal", "amendment_tier_route"} {
		if got := scalarInt(t, s.store,
			`SELECT count(*) FROM `+table+` WHERE application = $1`, reference); got != 0 {
			t.Fatalf("%s rows after refusal = %d, want 0", table, got)
		}
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND target = $1`, reference); got < 1 {
		t.Fatalf("refusal audit rows = %d, want at least 1", got)
	}
}

func intPointer(value int) *int { return &value }

func TestE2fWalk(t *testing.T) {
	t.Parallel()
	t.Run("missing", runE2fMissingWalkIn)
	t.Run("identity", runE2fIdentityProofValidation)
	t.Run("poa", runE2fPOAValidation)
	t.Run("bank", runE2fWalkInBankSuccess)
	t.Run("address", runE2fWalkInAddressSuccess)
}

func runE2fMissingWalkIn(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Walk Road")
	amendment := createAssistedAmendment(t, s, approved.Party, proposed)
	rec := s.request(t, tokenMakerA, http.MethodPost, submitPath(amendment.Reference),
		walkInSubmitBody(t, nil, nil), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	assertE2fRefusalProblem(t, rec.Body.Bytes(), http.StatusUnprocessableEntity, "/walk_in", reasonMissing)
	assertE2fDraftUnchanged(t, s, amendment.Reference, approved.Party)
}

func runE2fIdentityProofValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		proof  []string
		reason string
	}{
		{name: "missing", proof: nil, reason: reasonMissing},
		{name: "one", proof: []string{"REPIDENT001"}, reason: reasonInsufficientProofs},
		{name: "duplicate", proof: []string{"REPIDENT001", "REPIDENT001"}, reason: reasonInsufficientProofs},
		{name: "invalid", proof: []string{"BAD/TOKEN01", "BAD/TOKEN02"}, reason: reasonInvalidFormat},
		{name: "blank", proof: []string{"  "}, reason: "blank"},
		{name: "mixed", proof: []string{"REPIDENT001", "REPIDENT002", "BAD"}, reason: reasonInvalidFormat},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			approved := approveIndividual(t, s)
			proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Proof Road")
			amendment := createAssistedAmendment(t, s, approved.Party, proposed)
			rec := s.request(t, tokenMakerA, http.MethodPost, submitPath(amendment.Reference),
				walkInSubmitBody(t, walkInPayload(tc.proof, []string{"POA12345678"}, false, ""), nil), "")
			assertStatus(t, rec, http.StatusUnprocessableEntity)
			assertE2fRefusalProblem(t, rec.Body.Bytes(), http.StatusUnprocessableEntity, walkInIdentityPointer, tc.reason)
			assertE2fDraftUnchanged(t, s, amendment.Reference, approved.Party)
		})
	}
}

func runE2fPOAValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		poa        []string
		digital    bool
		digitalRef string
		pointer    string
		reason     string
	}{
		{name: "missing", poa: nil, pointer: walkInPOAPointer, reason: reasonMissing},
		{name: "blank", poa: []string{" "}, pointer: walkInPOAPointer, reason: "blank"},
		{name: "invalid", poa: []string{"BAD/TOKEN"}, pointer: walkInPOAPointer, reason: reasonInvalidFormat},
		{name: "digital", poa: []string{"POA12345678"}, digital: true,
			digitalRef: "BAD/REF", pointer: walkInDigitalPointer, reason: reasonInvalidFormat},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			approved := approveIndividual(t, s)
			proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 POA Road")
			amendment := createAssistedAmendment(t, s, approved.Party, proposed)
			rec := s.request(t, tokenMakerA, http.MethodPost, submitPath(amendment.Reference),
				walkInSubmitBody(t, walkInPayload([]string{"REPIDENT001", "REPIDENT002"},
					tc.poa, tc.digital, tc.digitalRef), nil), "")
			assertStatus(t, rec, http.StatusUnprocessableEntity)
			assertE2fRefusalProblem(t, rec.Body.Bytes(), http.StatusUnprocessableEntity, tc.pointer, tc.reason)
			assertE2fDraftUnchanged(t, s, amendment.Reference, approved.Party)
		})
	}
}

func runE2fWalkInBankSuccess(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	allowBankTokenForProof(t, s, e2fWalkInBankToken, "PROOF12345")
	proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	proposed["bank_reference"] = e2fWalkInBankToken
	amendment := createAssistedAmendment(t, s, approved.Party, proposed)
	body := walkInSubmitBody(t, walkInPayload(
		[]string{"REPIDENT001", "REPIDENT002"}, []string{"POA12345678"}, true, e2fDigitalMandate),
		map[string]any{"step_up_proof": "step-up-proof-123", "evidence_references": []string{"BANKPROOF12345"}})
	rec := s.request(t, tokenMakerA, http.MethodPost, submitPath(amendment.Reference), body, "")
	assertStatus(t, rec, http.StatusOK)
	if got := decodeApp(t, rec).State; got != StateSubmitted {
		t.Fatalf("walk-in submitted state = %q, want submitted", got)
	}
	assertE2fWalkInAuthorityStored(t, s, amendment.Reference)
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	assertAmendmentNotice(t, s, amendment.Reference, DecisionApproved)
	if got := effectiveBank(t, s, approved.Party, 2); got != e2fWalkInBankToken {
		t.Fatalf("walk-in approved bank = %q, want %q", got, e2fWalkInBankToken)
	}
}

func assertE2fWalkInAuthorityStored(t *testing.T, s *testServer, reference string) {
	t.Helper()
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM walk_in_authority WHERE application = $1 AND application_revision = 1
		   AND cardinality(identity_evidence_references) = 2
		   AND cardinality(power_of_attorney_references) = 1
		   AND digital_bank_authority = true AND digital_bank_authority_reference = $2`,
		reference, e2fDigitalMandate); got != 1 {
		t.Fatalf("stored walk-in authority rows = %d, want 1", got)
	}
}

func runE2fWalkInAddressSuccess(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2mForceReview(s)
	approved := approveIndividual(t, s)
	proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Walk Address Road")
	amendment := createAssistedAmendment(t, s, approved.Party, proposed)
	rec := s.request(t, tokenMakerA, http.MethodPost, submitPath(amendment.Reference),
		walkInSubmitBody(t, walkInPayload([]string{"REPIDENT001", "REPIDENT002"},
			[]string{"POA12345678"}, false, ""), nil), "")
	assertStatus(t, rec, http.StatusOK)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM walk_in_authority WHERE application = $1 AND digital_bank_authority = false`,
		amendment.Reference); got != 1 {
		t.Fatalf("walk-in address authority rows = %d, want 1", got)
	}
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	if got := scalarString(t, s.store,
		`SELECT profile->'addresses'->0->>'first_line'
		 FROM party_profile_version WHERE party = $1 AND revision = 2`, approved.Party); got != "2 Walk Address Road" {
		t.Fatalf("walk-in address after approval = %q", got)
	}
}

func TestE2fCase2SharedBankReference(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	first := approveIndividual(t, s)
	second := e2fApproveSharedBankHolder(t, s)
	amendment := e2fSubmitSharedBankProposal(t, s, first.Party)
	e2fAssertSharedProposalStored(t, s, amendment.reference, first.Party, second)
	e2fAssertSharedEmissionResponseIsPrivate(t, s, amendment.reference, second)
	e2fAssertRepeatedEvaluationIsIdempotent(t, s, amendment, second)
	e2fAssertSharedClearanceRequiresConfirmation(t, s, first.Party, amendment.reference)
	e2fAssertSharedClearedWithConfirmation(t, s, first.Party, second, amendment.reference)
}

func e2fApproveSharedBankHolder(t *testing.T, s *testServer) Application {
	t.Helper()
	allowBankTokenForProof(t, s, e2fSharedBankToken, "PROOF12345")
	profile := withAddress(individualWith("000000009", "Grace", "Hopper"), "2 Shared Road")
	profile["bank_reference"] = e2fSharedBankToken
	draft := createDraft(t, s, tokenOther, "individual", "full", profile)
	assertStatus(t, submitDraft(t, s, tokenOther, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeApp(t, rec)
}

type e2fSubmittedAmendment struct {
	reference string
	party     string
	bank      string
}

func e2fSubmitSharedBankProposal(t *testing.T, s *testServer, partyRef string) e2fSubmittedAmendment {
	t.Helper()
	allowBankTokenForProof(t, s, e2fSharedBankToken, "PROOF12345")
	proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	proposed["bank_reference"] = e2fSharedBankToken
	amendment := createAmendment(t, s, proposed)
	rec := s.request(t, tokenOwner, http.MethodPost, submitPath(amendment.Reference), mustJSON(t, map[string]any{
		"revision": 1, "step_up_proof": "step-up-proof-123",
		"evidence_references": []string{"BANKPROOF12345"},
	}), "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.SharedBank == nil || !app.SharedBank.Shared || app.SharedBank.Cleared ||
		!app.SharedBank.RequiresBankConfirmation {
		t.Fatalf("shared bank status = %+v, want shared and uncleared", app.SharedBank)
	}
	return e2fSubmittedAmendment{reference: amendment.Reference, party: partyRef, bank: e2fSharedBankToken}
}

func e2fAssertSharedProposalStored(t *testing.T, s *testServer, reference, partyRef string, second Application) {
	t.Helper()
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM shared_bank_request
		 WHERE application = $1 AND party = $2 AND bank_reference = $3
		   AND shared = true AND cleared = false AND confirmation_reference = ''`,
		reference, partyRef, e2fSharedBankToken); got != 1 {
		t.Fatalf("shared bank request rows = %d, want 1 uncleared shared row", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM risk_signal
		 WHERE application = $1 AND signal_type = 'shared_bank_reference'
		   AND severity = 'elevated' AND bank_reference = $2 AND state = 'queued'`,
		reference, e2fSharedBankToken); got != 1 {
		t.Fatalf("risk signal rows = %d, want exactly 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM risk_signal WHERE party = $1 OR taxpayer = $2 OR bank_reference = $3`,
		second.Party, second.TaxpayerRef, second.Taxpayer.TIN); got != 0 {
		t.Fatalf("risk signal leaked another holder field = %d", got)
	}
}

func e2fAssertSharedEmissionResponseIsPrivate(t *testing.T, s *testServer, reference string, second Application) {
	t.Helper()
	rec := s.request(t, tokenOwner, http.MethodGet, "/api/v1/registrations/"+reference, "", "")
	assertStatus(t, rec, http.StatusOK)
	body := rec.Body.String()
	for _, forbidden := range []string{second.Taxpayer.TIN, second.Party, second.TaxpayerRef, second.Owner} {
		if forbidden != "" && strings.Contains(body, forbidden) {
			t.Fatalf("owner-facing response leaked another holder value %q: %s", forbidden, body)
		}
	}
}

func e2fAssertRepeatedEvaluationIsIdempotent(t *testing.T, s *testServer, amendment e2fSubmittedAmendment, second Application) {
	t.Helper()
	err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		app, found, err := loadApplication(ctx, tx, amendment.reference, false)
		if err != nil || !found {
			return err
		}
		for i := 0; i < 2; i++ {
			if err := s.svc.evaluateSharedBankProposal(ctx, tx, app,
				second.TaxpayerRef, amendment.bank, fixedInstant); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("repeated shared evaluation: %v", err)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM risk_signal WHERE application = $1`, amendment.reference); got != 1 {
		t.Fatalf("risk signals after repeated evaluation = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM shared_bank_request WHERE application = $1`, amendment.reference); got != 1 {
		t.Fatalf("shared bank rows after repeated evaluation = %d, want 1", got)
	}
}

func e2fAssertSharedClearanceRequiresConfirmation(t *testing.T, s *testServer, partyRef, reference string) {
	t.Helper()
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusConflict)
	assertE2fRefusalProblem(t, rec.Body.Bytes(), http.StatusConflict,
		bankConfirmationPtr, reasonBankConfirmationRequired)
	e2fAssertSharedStillUncleared(t, s, partyRef, reference)

	bad := mustJSON(t, map[string]any{"revision": 1, "bank_confirmation_reference": "BAD"})
	badRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(reference), bad, "")
	assertStatus(t, badRec, http.StatusUnprocessableEntity)
	assertE2fRefusalProblem(t, badRec.Body.Bytes(), http.StatusUnprocessableEntity,
		bankConfirmationPtr, reasonInvalidFormat)
	e2fAssertSharedStillUncleared(t, s, partyRef, reference)
}

func e2fAssertSharedStillUncleared(t *testing.T, s *testServer, partyRef, reference string) {
	t.Helper()
	if got := scalarString(t, s.store,
		`SELECT state FROM party_application WHERE reference = $1`, reference); got != StateSubmitted {
		t.Fatalf("shared proposal state after refused clear = %q, want submitted", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM shared_bank_request
		 WHERE application = $1 AND shared = true AND cleared = false AND confirmation_reference = ''`,
		reference); got != 1 {
		t.Fatalf("shared row changed by refused clear = %d", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM risk_signal WHERE application = $1 AND state = 'queued'`, reference); got != 1 {
		t.Fatalf("risk signal changed by refused clear = %d", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_profile_version WHERE party = $1`, partyRef); got != 1 {
		t.Fatalf("profile versions after refused clear = %d, want 1", got)
	}
	if got := effectiveBank(t, s, partyRef, 1); got != "BANKREF12345" {
		t.Fatalf("effective bank after refused clear = %q", got)
	}
}

func e2fAssertSharedClearedWithConfirmation(t *testing.T, s *testServer, partyRef string, second Application, reference string) {
	t.Helper()
	body := mustJSON(t, map[string]any{
		"revision": 1, "bank_confirmation_reference": e2fBankConfirmToken,
	})
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(reference), body, "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.State != StateCompleted || app.SharedBank == nil || !app.SharedBank.Shared || !app.SharedBank.Cleared ||
		app.SharedBank.RequiresBankConfirmation {
		t.Fatalf("cleared shared application = %+v shared=%+v", app, app.SharedBank)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM shared_bank_request
		 WHERE application = $1 AND shared = true AND cleared = true AND confirmation_reference = $2`,
		reference, e2fBankConfirmToken); got != 1 {
		t.Fatalf("cleared shared rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM risk_signal WHERE application = $1 AND state = 'cleared'`, reference); got != 1 {
		t.Fatalf("cleared risk signal rows = %d, want 1", got)
	}
	if got := effectiveBank(t, s, partyRef, 2); got != e2fSharedBankToken {
		t.Fatalf("effective bank after shared approval = %q", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_profile_version WHERE party = $1`, second.Party); got != 1 {
		t.Fatalf("other holder profile versions = %d, want 1", got)
	}
}

func TestE2fAuthorityHelpers(t *testing.T) {
	t.Parallel()
	if !errors.Is(ErrWalkInBankAuthority, domain.ErrForbidden) || !errors.Is(ErrWalkInBankAuthority, ErrWalkInBankAuthority) {
		t.Fatal("walk-in bank authority error does not unwrap to forbidden")
	}
	if !errors.Is(ErrBankConfirmationRequired, domain.ErrConflict) || !errors.Is(ErrBankConfirmationRequired, ErrBankConfirmationRequired) {
		t.Fatal("bank confirmation error does not unwrap to conflict")
	}
	if got := (&WalkInBankAuthorityError{}).Error(); !strings.Contains(got, "digital bank authority") {
		t.Fatalf("walk-in error text = %q", got)
	}
	if got := (&BankConfirmationRequiredError{}).Error(); !strings.Contains(got, "bank confirmation") {
		t.Fatalf("bank confirmation error text = %q", got)
	}
}
