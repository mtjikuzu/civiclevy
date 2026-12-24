package registration

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type tirionE4fFixture struct {
	s      *testServer
	app    Application
	active map[string]TypeRegistration
	filing SuspensionFilingFixture
	open   *LocalOpenCasesAdapter
	clock  *mutableClock
}

func tirionE4fNewFixture(t *testing.T, number, given, family, turnover string,
	selections ...map[string]any) *tirionE4fFixture {
	t.Helper()
	open := NewLocalOpenCasesAdapter()
	filing := newSuspensionFilingAdapter()
	s := newTestServerWith(t,
		WithOpenCasesPort(open), WithSuspensionFilingPort(filing))
	clk := useMutableClock(t, s)
	clk.Set(time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC))
	app := approveBusiness(t, s, number, given, family, turnover, []any{})
	today := "2026-06-01"
	items := make([]map[string]any, 0, len(selections))
	for _, selection := range selections {
		cloned := make(map[string]any, len(selection)+1)
		for key, value := range selection {
			cloned[key] = value
		}
		if _, ok := cloned["requested_start"]; !ok {
			cloned["requested_start"] = today
		}
		items = append(items, cloned)
	}
	active := map[string]TypeRegistration{}
	if len(items) > 0 {
		batch := createLaterTypeBatch(t, s, tokenOwner, app.Taxpayer.TIN, items...)
		for _, reg := range batch.Registrations {
			approve := s.request(t, tokenCheckerA, http.MethodPost,
				typeActionPath(app.Taxpayer.TIN, reg.Reference, "approve"), approveBody(t, 1), "")
			assertStatus(t, approve, http.StatusOK)
			approved := decodeTypeRegistration(t, approve)
			if approved.State != TypeRegistrationStateActive {
				t.Fatalf("activated type %s = %+v", approved.Type, approved)
			}
			active[approved.Type] = approved
		}
	}
	clk.Set(time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC))
	seedZeroBalances(t, s, activeReferences(active)...)
	return &tirionE4fFixture{
		s: s, app: app, active: active, filing: filing, open: open, clock: clk,
	}
}

func tirionE4fProposeClose(t *testing.T, fx *tirionE4fFixture,
	path, reference string, verification map[string]any) TypeStatusRequest {
	t.Helper()
	eventDate := "2026-06-18"
	extra := map[string]any{
		"supporting_reference": reference,
		"event_date":           eventDate,
	}
	if verification != nil {
		extra["verification"] = verification
	}
	propose := fx.s.request(t, tokenMakerA, http.MethodPost, path,
		proposeStatusBody(t, 1, TypeStatusProposalClose, "type cessation", extra), "")
	assertStatus(t, propose, http.StatusOK)
	return decodeTypeStatusRequest(t, propose)
}

func tirionE4fVATSelections() []map[string]any {
	return []map[string]any{{"type": "vat"}, {"type": "income_tax"}}
}

func TestE4fGivenVATBelowThresholdCessationWithoutEvidenceKeepsVATOpen(t *testing.T) {
	t.Parallel()
	fx := tirionE4fNewFixture(t, "000000941", "Nina", "North", "100000.00",
		map[string]any{"type": "vat", "voluntary": true},
		map[string]any{"type": "income_tax"})
	vat := fx.active["vat"]
	if !vat.Voluntary {
		t.Fatalf("fixture VAT registration = %+v, want voluntary below-threshold VAT", vat)
	}
	sibling := fx.active["income_tax"]
	statusReq := tirionE4fProposeClose(t, fx,
		typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
		"CESS-BELOW-1", nil)
	if statusReq.DecisionState != TypeStatusRequestPending ||
		statusReq.VerificationState != VerificationOutcomeBlockedMissingProof ||
		!slicesContains(statusReq.MissingProofs, ProofClosureEvidence) {
		t.Fatalf("below-threshold closure case = %+v", statusReq)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT verification_state FROM taxpayer_status_request WHERE reference = $1`,
		statusReq.Reference); got != VerificationOutcomeBlockedMissingProof {
		t.Fatalf("persisted closure case verification = %q", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT array_to_string(missing_proofs, ',') FROM taxpayer_status_request WHERE reference = $1`,
		statusReq.Reference); got != ProofClosureEvidence {
		t.Fatalf("persisted closure case missing proofs = %q", got)
	}

	checker := fx.s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(fx.app.Taxpayer.TIN, vat.Reference, statusReq.Reference, "approve"),
		actionBody(t, 1, "checker attempts closure"), "")
	assertStatus(t, checker, http.StatusConflict)
	problem := decodeProblem(t, checker)
	if issue, ok := findIssue(problem.Errors, "/missing_proofs"); !ok ||
		issue.Reason != "missing_proof" || !strings.Contains(issue.Detail, ProofClosureEvidence) {
		t.Fatalf("missing proof problem = %+v", problem.Errors)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT state FROM type_registration WHERE reference = $1`, vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("VAT state after blocked closure = %q, want active", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT state FROM type_registration WHERE reference = $1`, sibling.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("sibling state after blocked closure = %q, want active", got)
	}
	verifyRec := fx.s.request(t, tokenMakerA, http.MethodGet,
		deregistrationVerificationPath(fx.app.Taxpayer.TIN, statusReq.Reference), "", "")
	assertStatus(t, verifyRec, http.StatusOK)
	verification := decodeDeregistrationVerification(t, verifyRec)
	if verification.Outcome != VerificationOutcomeBlockedMissingProof ||
		!slicesContains(verification.MissingProofs, ProofClosureEvidence) {
		t.Fatalf("closure verification case = %+v", verification)
	}
}

func TestE4fGivenTwoActiveTypesVerifiedVATCessationWithdrawnRestoresVATOnly(t *testing.T) {
	t.Parallel()
	fx := tirionE4fNewFixture(t, "000000942", "Owen", "Opal", "500000.00",
		tirionE4fVATSelections()...)
	vat := fx.active["vat"]
	sibling := fx.active["income_tax"]
	// An open sibling case must not block or leak into the scoped VAT case.
	fx.open.SeedOpenCase(OpenCase{Reference: "audit-sibling-1", TaxType: "income_tax",
		Kind: "audit", State: "open"})

	statusReq := tirionE4fProposeClose(t, fx,
		typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
		"CESS-VAT-18", documentaryClosureVerification("CESS-VAT-18", "2026-06-18"))
	e4fAssertVATTruncation(t, fx, statusReq, vat, sibling)
	e4fAssertScopedClearanceCleared(t, fx, statusReq.Reference)

	withdraw := fx.s.request(t, tokenMakerA, http.MethodPost,
		typeStatusDecisionPath(fx.app.Taxpayer.TIN, vat.Reference, statusReq.Reference, "withdraw"),
		actionBody(t, 1, "applicant withdrew"), "")
	assertStatus(t, withdraw, http.StatusOK)
	withdrawn := decodeTypeRegistration(t, withdraw)
	if withdrawn.State != TypeRegistrationStateActive {
		t.Fatalf("withdrawn VAT registration = %+v, want active", withdrawn)
	}
	e4fAssertVATRestore(t, fx, statusReq, vat, sibling)

	replayed := fx.s.request(t, tokenMakerA, http.MethodPost,
		typeStatusDecisionPath(fx.app.Taxpayer.TIN, vat.Reference, statusReq.Reference, "withdraw"),
		actionBody(t, 1, "applicant withdrew again"), "")
	assertStatus(t, replayed, http.StatusOK)
	e4fAssertWithdrawalReplayEffects(t, fx, statusReq, vat, sibling)
}

func e4fAssertVATTruncation(t *testing.T, fx *tirionE4fFixture, statusReq TypeStatusRequest,
	vat, sibling TypeRegistration) {
	t.Helper()
	if statusReq.VerificationState != VerificationOutcomeConfirmed {
		t.Fatalf("verified VAT closure case = %+v", statusReq)
	}
	dispatchClosure(t, fx.s)
	truncations := fx.filing.FinalPeriodInstructions()
	if len(truncations) != 1 {
		t.Fatalf("truncation instructions = %+v, want 1", truncations)
	}
	truncate := truncations[0]
	if truncate.CaseReference != statusReq.Reference ||
		truncate.Reference != statusReq.Reference+"-filing-truncate" ||
		truncate.Instruction != FilingInstructionTruncate ||
		truncate.EffectiveDate != "2026-06-18" {
		t.Fatalf("truncation instruction = %+v", truncate)
	}
	e4fAssertVATTruncationTargets(t, truncate.Targets, vat)
	if got := mustJSON(t, truncate); strings.Contains(got, sibling.Reference) {
		t.Fatalf("sibling account leaked into truncation payload: %s", got)
	}
	e4fAssertStoredTruncateInstruction(t, fx, statusReq, truncate, vat)
}

func e4fAssertStoredTruncateInstruction(t *testing.T, fx *tirionE4fFixture, statusReq TypeStatusRequest,
	truncate FilingFinalPeriodInstruction, vat TypeRegistration,
) {
	t.Helper()
	requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, FilingInstructionTruncate,
		statusReq.Reference, fx.app.TaxpayerRef, "", 1)
	stored := requireStoredFinalPeriodInstruction(t, fx.filing, fx.s.store, statusReq.Reference)
	if stored.CaseReference != truncate.CaseReference || stored.Reference != truncate.Reference ||
		stored.Instruction != truncate.Instruction || stored.EffectiveDate != truncate.EffectiveDate ||
		mustJSON(t, stored.Targets) != mustJSON(t, truncate.Targets) {
		t.Fatalf("stored truncate instruction = %+v, want %+v", stored, truncate)
	}
	if len(stored.Targets) != 1 || stored.Targets[0].Registration != vat.Reference ||
		stored.Targets[0].TaxType != "vat" {
		t.Fatalf("stored truncate targets = %+v, want VAT alone", stored.Targets)
	}
}

func e4fAssertStoredRestoreInstruction(t *testing.T, fx *tirionE4fFixture, statusReq TypeStatusRequest,
	restore FilingRestoreInstruction, vat TypeRegistration,
) {
	t.Helper()
	requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, FilingInstructionRestore,
		statusReq.Reference, fx.app.TaxpayerRef, "", 1)
	stored := requireStoredRestoreInstruction(t, fx.filing, fx.s.store, statusReq.Reference)
	if stored.CaseReference != restore.CaseReference || stored.Reference != restore.Reference ||
		stored.Instruction != restore.Instruction || stored.EffectiveDate != restore.EffectiveDate ||
		mustJSON(t, stored.Targets) != mustJSON(t, restore.Targets) {
		t.Fatalf("stored restore instruction = %+v, want %+v", stored, restore)
	}
	if len(stored.Targets) != 1 || stored.Targets[0].Registration != vat.Reference ||
		stored.Targets[0].TaxType != "vat" {
		t.Fatalf("stored restore targets = %+v, want VAT alone", stored.Targets)
	}
}

func e4fAssertVATTruncationTargets(t *testing.T, targets []FilingPeriodTarget, vat TypeRegistration) {
	t.Helper()
	if len(targets) != 1 || targets[0].Registration != vat.Reference ||
		targets[0].TaxType != "vat" ||
		targets[0].FinalPeriodStart != "2026-06-01" ||
		targets[0].FinalPeriodEnd != "2026-06-18" ||
		targets[0].DueDate != "2026-06-28" ||
		targets[0].CancelledFrom != "2026-07-01" {
		t.Fatalf("truncation targets = %+v", targets)
	}
}

func e4fAssertScopedClearanceCleared(t *testing.T, fx *tirionE4fFixture, caseRef string) {
	t.Helper()
	clearance, err := fx.s.svc.GetDeregistrationClearance(t.Context(), caseRef)
	if err != nil {
		t.Fatalf("get scoped clearance: %v", err)
	}
	if clearance.ClosureBlocked || clearance.State != DeregistrationClearanceStateCleared {
		t.Fatalf("scoped clearance = %+v, want cleared despite sibling open case", clearance)
	}
}

func e4fAssertVATRestore(t *testing.T, fx *tirionE4fFixture, statusReq TypeStatusRequest,
	vat, sibling TypeRegistration) {
	t.Helper()
	dispatchClosure(t, fx.s)
	restores := fx.filing.RestoreInstructions()
	if len(restores) != 1 {
		t.Fatalf("restore instructions = %+v, want 1", restores)
	}
	restore := restores[0]
	if restore.CaseReference != statusReq.Reference ||
		restore.Reference != statusReq.Reference+"-filing-restore" ||
		restore.Instruction != FilingInstructionRestore ||
		restore.EffectiveDate != "2026-06-18" {
		t.Fatalf("restore instruction = %+v", restore)
	}
	if len(restore.Targets) != 1 || restore.Targets[0].Registration != vat.Reference ||
		restore.Targets[0].TaxType != "vat" {
		t.Fatalf("restore targets = %+v, want VAT alone", restore.Targets)
	}
	if got := mustJSON(t, restore); strings.Contains(got, sibling.Reference) {
		t.Fatalf("sibling account leaked into restore payload: %s", got)
	}
	e4fAssertStoredRestoreInstruction(t, fx, statusReq, restore, vat)
}

func e4fAssertWithdrawalReplayEffects(t *testing.T, fx *tirionE4fFixture, statusReq TypeStatusRequest,
	vat, sibling TypeRegistration,
) {
	t.Helper()
	dispatchClosure(t, fx.s)
	if got := len(fx.filing.RestoreInstructions()); got != 1 {
		t.Fatalf("restore instructions after replay = %d, want 1", got)
	}
	requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, FilingInstructionTruncate,
		statusReq.Reference, fx.app.TaxpayerRef, "", 1)
	requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, FilingInstructionRestore,
		statusReq.Reference, fx.app.TaxpayerRef, "", 1)
	for _, reference := range []string{vat.Reference, sibling.Reference} {
		if got := scalarString(t, fx.s.store,
			`SELECT state FROM type_registration WHERE reference = $1`, reference); got != TypeRegistrationStateActive {
			t.Fatalf("registration %s state after withdrawal = %q, want active", reference, got)
		}
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM type_registration_status_request
		 WHERE registration = $1 AND proposed_state = 'closed' AND decision_state = 'pending'`,
		vat.Reference); got != 0 {
		t.Fatalf("pending closure requests after withdrawal = %d, want 0", got)
	}
}

func TestE4fGroundOutcomes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		verification map[string]any
		seedRegister bool
		wantBlocked  bool
		wantState    string
	}{
		{
			name:         "evidence accepted without register confirmation",
			verification: documentaryClosureVerification("CESS-BELOW-EVIDENCE", "2026-06-18"),
			wantState:    TypeRegistrationStateClosed,
		},
		{
			name:         "register confirmation needs no extra proof",
			seedRegister: true,
			wantState:    TypeRegistrationStateClosed,
		},
		{
			name:        "no register confirmation and no evidence blocks",
			wantBlocked: true,
			wantState:   TypeRegistrationStateActive,
		},
	}
	for index, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			number := []string{"000000943", "000000944", "000000945"}[index]
			fx := tirionE4fNewFixture(t, number, "Pia", "Pearl", "100000.00",
				map[string]any{"type": "vat", "voluntary": true})
			vat := fx.active["vat"]
			if tc.seedRegister {
				e4fSeedRegisterClosureConfirmation(t, fx)
			}
			statusReq := tirionE4fProposeClose(t, fx,
				typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
				"CESS-BELOW-"+tc.name, tc.verification)
			e4fAssertGroundProposalOutcome(t, statusReq, tc.wantBlocked)
			approve := fx.s.request(t, tokenCheckerA, http.MethodPost,
				typeStatusDecisionPath(fx.app.Taxpayer.TIN, vat.Reference, statusReq.Reference, "approve"),
				actionBody(t, 1, "closure review"), "")
			e4fAssertGroundApprovalStatus(t, approve, tc.wantBlocked)
			if got := scalarString(t, fx.s.store,
				`SELECT state FROM type_registration WHERE reference = $1`, vat.Reference); got != tc.wantState {
				t.Fatalf("VAT state = %q, want %q", got, tc.wantState)
			}
		})
	}
}

func e4fSeedRegisterClosureConfirmation(t *testing.T, fx *tirionE4fFixture) {
	t.Helper()
	adapter, ok := fx.s.svc.groundVerification.(*LocalGroundVerificationAdapter)
	if !ok {
		t.Fatalf("default ground adapter = %T", fx.s.svc.groundVerification)
	}
	adapter.SeedConfirmation(fx.app.Taxpayer.TIN, GroundClosure, GroundConfirmation{
		Issuer: "Company Register", ExternalReference: "REG-CLOSE-18",
		ConfirmedOn: "2026-06-18", EventDate: "2026-06-18",
	})
}

func e4fAssertGroundProposalOutcome(t *testing.T, statusReq TypeStatusRequest, wantBlocked bool) {
	t.Helper()
	if wantBlocked {
		if statusReq.VerificationState != VerificationOutcomeBlockedMissingProof ||
			!slicesContains(statusReq.MissingProofs, ProofClosureEvidence) {
			t.Fatalf("blocked proposal = %+v", statusReq)
		}
		return
	}
	if statusReq.VerificationState != VerificationOutcomeConfirmed ||
		len(statusReq.MissingProofs) != 0 || statusReq.TerminalOutcome != TerminalOutcomeClosure {
		t.Fatalf("verified proposal = %+v", statusReq)
	}
}

func e4fAssertGroundApprovalStatus(t *testing.T, approve *httptest.ResponseRecorder, wantBlocked bool) {
	t.Helper()
	if wantBlocked {
		assertStatus(t, approve, http.StatusConflict)
		return
	}
	assertStatus(t, approve, http.StatusOK)
}

func TestE4fDirectApprovalBlockedUntilAllClearanceGatesPass(t *testing.T) {
	t.Parallel()
	fx := tirionE4fNewFixture(t, "000000946", "Quin", "Quartz", "500000.00",
		tirionE4fVATSelections()...)
	vat := fx.active["vat"]
	sibling := fx.active["income_tax"]
	fx.open.SeedOpenCase(OpenCase{Reference: "audit-vat-9", TaxType: "vat",
		Kind: "audit", State: "open"})
	seedBalance(t, fx.s, vat.Reference, unpaidDebit("200.00", "2026-06-18"))

	statusReq := tirionE4fProposeClose(t, fx,
		typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
		"CESS-GATES-9", documentaryClosureVerification("CESS-GATES-9", "2026-06-18"))
	clearance, err := fx.s.svc.GetDeregistrationClearance(t.Context(), statusReq.Reference)
	if err != nil {
		t.Fatalf("get blocked clearance: %v", err)
	}
	if !clearance.ClosureBlocked || clearance.State != DeregistrationClearanceStateBlocked {
		t.Fatalf("clearance = %+v, want blocked", clearance)
	}
	_, err = fx.s.svc.ApproveTypeStatus(t.Context(), e4bChecker, "req-e4f-blocked-approve",
		fx.app.Taxpayer.TIN, vat.Reference, statusReq.Reference,
		TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("closure review")})
	var blocked *DeregistrationClearanceBlockedError
	if !errors.As(err, &blocked) || !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("blocked type closure approval = %v, want DeregistrationClearanceBlockedError", err)
	}
	if len(blocked.Blocking) == 0 || !strings.Contains(blocked.Error(), SuspensionCheckOpenCases) ||
		!strings.Contains(blocked.Error(), SuspensionCheckBalances) {
		t.Fatalf("blocking reasons = %+v", blocked.Blocking)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT state FROM type_registration WHERE reference = $1`, vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("VAT state while gates blocked = %q, want active", got)
	}

	fx.open.CloseOpenCase("vat", "audit-vat-9")
	seedBalance(t, fx.s, vat.Reference, zeroBalance())
	approve := fx.s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(fx.app.Taxpayer.TIN, vat.Reference, statusReq.Reference, "approve"),
		actionBody(t, 1, "gates now clear"), "")
	assertStatus(t, approve, http.StatusOK)
	closed := decodeTypeRegistration(t, approve)
	if closed.State != TypeRegistrationStateClosed || closed.EffectiveEnd != "2026-06-18" {
		t.Fatalf("approved closure = %+v", closed)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT state FROM type_registration WHERE reference = $1`, sibling.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("sibling state after VAT closure = %q, want active", got)
	}
}

func TestE4fRoutes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		number       string
		turnover     string
		selection    map[string]any
		proposalPath func(tin, reference string) string
		decisionPath func(tin, reference, request string) string
	}{
		{
			name: "compulsory tin path", number: "000000947", turnover: "500000.00",
			selection:    map[string]any{"type": "vat"},
			proposalPath: typeStatusRequestsPath,
			decisionPath: func(tin, reference, request string) string {
				return typeStatusDecisionPath(tin, reference, request, "approve")
			},
		},
		{
			name: "compulsory reference path", number: "000000948", turnover: "500000.00",
			selection: map[string]any{"type": "vat"},
			proposalPath: func(_, reference string) string {
				return "/api/v1/type-registrations/" + reference + "/status-requests"
			},
			decisionPath: func(_, _, request string) string {
				return "/api/v1/type-status-requests/" + request + "/approve"
			},
		},
		{
			name: "voluntary tin path", number: "000000949", turnover: "100000.00",
			selection:    map[string]any{"type": "vat", "voluntary": true},
			proposalPath: typeStatusRequestsPath,
			decisionPath: func(tin, reference, request string) string {
				return "/api/v1/taxpayers/" + tin + "/tax-types/" + reference +
					"/status-requests/" + request + "/approve"
			},
		},
		{
			name: "voluntary reference path", number: "000000950", turnover: "100000.00",
			selection: map[string]any{"type": "vat", "voluntary": true},
			proposalPath: func(_, reference string) string {
				return "/api/v1/type-registrations/" + reference + "/status-requests"
			},
			decisionPath: func(_, reference, request string) string {
				return "/api/v1/type-registrations/" + reference +
					"/status-requests/" + request + "/approve"
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := tirionE4fNewFixture(t, tc.number, "Rhea", "Reed", tc.turnover, tc.selection)
			vat := fx.active["vat"]
			statusReq := tirionE4fProposeClose(t, fx,
				tc.proposalPath(fx.app.Taxpayer.TIN, vat.Reference),
				"CESS-ROUTE-"+tc.number,
				documentaryClosureVerification("CESS-ROUTE-"+tc.number, "2026-06-18"))
			if statusReq.DecisionState != TypeStatusRequestPending ||
				statusReq.VerificationState != VerificationOutcomeConfirmed {
				t.Fatalf("proposed route case = %+v", statusReq)
			}
			approve := fx.s.request(t, tokenCheckerA, http.MethodPost,
				tc.decisionPath(fx.app.Taxpayer.TIN, vat.Reference, statusReq.Reference),
				actionBody(t, 1, "route closure review"), "")
			assertStatus(t, approve, http.StatusOK)
			closed := decodeTypeRegistration(t, approve)
			if closed.State != TypeRegistrationStateClosed || closed.EffectiveEnd != "2026-06-18" {
				t.Fatalf("approved route closure = %+v", closed)
			}
			if got := scalarString(t, fx.s.store,
				`SELECT verification_state FROM taxpayer_status_request WHERE reference = $1`,
				statusReq.Reference); got != VerificationOutcomeConfirmed {
				t.Fatalf("scoped case verification after route approval = %q", got)
			}
		})
	}
}

func TestE4fRejectionRestoresOnlyScopeAndNeverApprovesClosure(t *testing.T) {
	t.Parallel()
	fx := tirionE4fNewFixture(t, "000000951", "Sage", "Silver", "500000.00",
		tirionE4fVATSelections()...)
	vat := fx.active["vat"]
	sibling := fx.active["income_tax"]
	statusReq := tirionE4fProposeClose(t, fx,
		typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
		"CESS-REJECT-1", documentaryClosureVerification("CESS-REJECT-1", "2026-06-18"))
	reject := fx.s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(fx.app.Taxpayer.TIN, vat.Reference, statusReq.Reference, "reject"),
		actionBody(t, 1, "grounds insufficient"), "")
	assertStatus(t, reject, http.StatusOK)
	rejected := decodeTypeRegistration(t, reject)
	if rejected.State != TypeRegistrationStateActive {
		t.Fatalf("rejected closure registration = %+v, want active", rejected)
	}
	dispatchClosure(t, fx.s)
	if got := len(fx.filing.RestoreInstructions()); got != 1 {
		t.Fatalf("restore instructions after rejection = %d, want 1", got)
	}
	restore := fx.filing.RestoreInstructions()[0]
	if len(restore.Targets) != 1 || restore.Targets[0].Registration != vat.Reference {
		t.Fatalf("restore targets after rejection = %+v, want VAT alone", restore.Targets)
	}
	if got := mustJSON(t, restore); strings.Contains(got, sibling.Reference) {
		t.Fatalf("sibling leaked into rejection restore payload: %s", got)
	}
	e4fAssertStoredRestoreInstruction(t, fx, statusReq, restore, vat)
	replay := fx.s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(fx.app.Taxpayer.TIN, vat.Reference, statusReq.Reference, "reject"),
		actionBody(t, 1, "grounds insufficient"), "")
	assertStatus(t, replay, http.StatusOK)
	dispatchClosure(t, fx.s)
	if got := len(fx.filing.RestoreInstructions()); got != 1 {
		t.Fatalf("restore instructions after rejection replay = %d, want 1", got)
	}
	requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, FilingInstructionRestore,
		statusReq.Reference, fx.app.TaxpayerRef, "", 1)
	for _, reference := range []string{vat.Reference, sibling.Reference} {
		if got := scalarString(t, fx.s.store,
			`SELECT state FROM type_registration WHERE reference = $1`, reference); got != TypeRegistrationStateActive {
			t.Fatalf("registration %s state after rejection = %q, want active", reference, got)
		}
	}
}

func TestE4fVerificationEndpointAndParentWithdrawalUseScopedCase(t *testing.T) {
	t.Parallel()
	fx := tirionE4fNewFixture(t, "000000952", "Tessa", "Thorn", "500000.00",
		tirionE4fVATSelections()...)
	vat := fx.active["vat"]
	sibling := fx.active["income_tax"]
	statusReq := tirionE4fProposeClose(t, fx,
		typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
		"CESS-LATE-1", nil)
	if statusReq.VerificationState != VerificationOutcomeBlockedMissingProof {
		t.Fatalf("initial closure case = %+v", statusReq)
	}
	body := mustJSON(t, map[string]any{
		"ground": GroundClosure, "event_date": "2026-06-18",
		"evidence": []any{map[string]any{
			"kind": ProofClosureEvidence, "reference": "CERT-LATE-1",
			"issuer": "Local Office", "issue_date": "2026-06-18",
		}},
	})
	verify := fx.s.request(t, tokenMakerA, http.MethodPost,
		deregistrationVerificationPath(fx.app.Taxpayer.TIN, statusReq.Reference), body, "")
	assertStatus(t, verify, http.StatusOK)
	verification := decodeDeregistrationVerification(t, verify)
	if verification.Outcome != VerificationOutcomeConfirmed ||
		verification.CaseReference != statusReq.Reference ||
		len(verification.MissingProofs) != 0 {
		t.Fatalf("late verification = %+v", verification)
	}

	// Withdraw through the parent-status withdrawal entry; it must target the
	// scoped type case, restore VAT only, and leave closure unapproved.
	view, err := fx.s.svc.WithdrawTaxpayerStatus(t.Context(), e4bMaker, "req-e4f-parent-withdraw",
		fx.app.Taxpayer.TIN, statusReq.Reference,
		TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("withdrawn via parent")})
	if err != nil {
		t.Fatalf("parent withdrawal delegate: %v", err)
	}
	if view.Status != TaxpayerStatusActive || view.Request == nil ||
		view.Request.DecisionState != TypeStatusRequestCancelled {
		t.Fatalf("parent withdrawal view = %+v", view)
	}
	dispatchClosure(t, fx.s)
	if got := len(fx.filing.RestoreInstructions()); got != 1 {
		t.Fatalf("restore instructions after parent withdrawal = %d, want 1", got)
	}
	restore := fx.filing.RestoreInstructions()[0]
	if len(restore.Targets) != 1 || restore.Targets[0].Registration != vat.Reference {
		t.Fatalf("restore targets = %+v, want VAT alone", restore.Targets)
	}
	e4fAssertStoredRestoreInstruction(t, fx, statusReq, restore, vat)
	replayed, err := fx.s.svc.WithdrawTaxpayerStatus(t.Context(), e4bMaker, "req-e4f-parent-withdraw-replay",
		fx.app.Taxpayer.TIN, statusReq.Reference,
		TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("withdrawn via parent")})
	if err != nil || replayed.Request == nil || replayed.Request.DecisionState != TypeStatusRequestCancelled {
		t.Fatalf("parent withdrawal replay = %+v/%v", replayed, err)
	}
	dispatchClosure(t, fx.s)
	if got := len(fx.filing.RestoreInstructions()); got != 1 {
		t.Fatalf("restore instructions after parent replay = %d, want 1", got)
	}
	requireStoredFilingInstructionCount(t, fx.filing, fx.s.store, FilingInstructionRestore,
		statusReq.Reference, fx.app.TaxpayerRef, "", 1)
	for _, reference := range []string{vat.Reference, sibling.Reference} {
		if got := scalarString(t, fx.s.store,
			`SELECT state FROM type_registration WHERE reference = $1`, reference); got != TypeRegistrationStateActive {
			t.Fatalf("registration %s state = %q, want active", reference, got)
		}
	}
}

func TestE4fDailyRecheckReevaluatesScopedClosureOnly(t *testing.T) {
	t.Parallel()
	fx := tirionE4fNewFixture(t, "000000953", "Ursula", "Umber", "500000.00",
		tirionE4fVATSelections()...)
	vat := fx.active["vat"]
	fx.open.SeedOpenCase(OpenCase{Reference: "audit-sibling-2", TaxType: "income_tax",
		Kind: "audit", State: "open"})
	statusReq := tirionE4fProposeClose(t, fx,
		typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
		"CESS-DAILY-1", documentaryClosureVerification("CESS-DAILY-1", "2026-06-18"))
	result := newDueWorkResult("2026-06-18")
	if err := fx.s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return fx.s.svc.recheckDeregistrationClearanceTx(ctx, tx, ScheduledServicePrincipal(),
			"req-e4f-daily", fx.clock.Now(), &result)
	}); err != nil {
		t.Fatalf("daily scoped clearance recheck: %v", err)
	}
	found := false
	for _, step := range result.Order {
		if step.Target == statusReq.Reference {
			found = true
		}
	}
	if !found {
		t.Fatalf("daily recheck order = %+v, want closure case %s", result.Order, statusReq.Reference)
	}
}
