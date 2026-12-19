package registration

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type e4eAdapterStub struct {
	mu      sync.Mutex
	result  GroundVerificationResult
	err     error
	queries []GroundVerificationQuery
}

func (s *e4eAdapterStub) VerifyGround(_ context.Context,
	query GroundVerificationQuery) (GroundVerificationResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queries = append(s.queries, query)
	if s.err != nil {
		return GroundVerificationResult{}, s.err
	}
	return s.result, nil
}

func (s *e4eAdapterStub) setError(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

func (s *e4eAdapterStub) queryCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.queries)
}

func e4eNotFoundStub() *e4eAdapterStub {
	return &e4eAdapterStub{result: GroundVerificationResult{
		Status: GroundConfirmationNotFound, Reason: "no authoritative confirmation available",
	}}
}

func e4eEvidenceBody(t *testing.T, ground string, evidence ...map[string]any) string {
	t.Helper()
	items := make([]any, 0, len(evidence))
	for _, item := range evidence {
		items = append(items, item)
	}
	return mustJSON(t, map[string]any{
		"revision": 1, "ground": ground, "evidence": items,
	})
}

func e4eApprovalError(t *testing.T, s *testServer, tin, caseReference string) error {
	t.Helper()
	_, err := s.svc.ApproveTaxpayerStatus(t.Context(), e4aCheckerPrincipal(), "req-e4e-approve",
		tin, caseReference, TaxpayerStatusDecisionRequest{
			Revision: stringInt(1), Reason: stringPtr("terminal ground review"),
		})
	return err
}

func e4eConfirmedDeathAdapter() *e4eAdapterStub {
	return &e4eAdapterStub{result: GroundVerificationResult{
		Status: GroundConfirmationConfirmed,
		Confirmation: &GroundConfirmation{
			Issuer: "Civil Registry", ExternalReference: "CIVIL-DEATH-701",
			ConfirmedOn: "2026-05-05", EventDate: "2026-05-04",
			Officials: []GroundOfficial{{
				Name: "Evelyn Executor", Contact: "evelyn@example.test",
				Address: "9 Will Road", Identifier: "EXEC-701", Capacity: "executor",
			}},
		},
	}}
}

func e4eProposeConfirmedDeath(t *testing.T, s *testServer, tin, deathDate string) TaxpayerStatusRequest {
	t.Helper()
	propose := proposeWithVerification(t, s, tin, TaxpayerStatusDeceased,
		"DEATH-701", deathDate, map[string]any{
			"ground": GroundDeath, "event_date": deathDate,
		})
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	if statusReq.VerificationState != VerificationOutcomeConfirmed ||
		statusReq.TerminalOutcome != TerminalOutcomeDeath {
		t.Fatalf("confirmed death proposal = %+v", statusReq)
	}
	return statusReq
}

func e4eAssertExecutorLinked(t *testing.T, s *testServer, caseRef string) {
	t.Helper()
	links, err := loadCaseLinkedPartyByRole(t.Context(), s.store, caseRef, LinkedPartyRoleExecutor)
	if err != nil || len(links) != 1 {
		t.Fatalf("executor links = %+v, err = %v", links, err)
	}
	link := links[0]
	if link.Name != "Evelyn Executor" || link.Identifier != "EXEC-701" ||
		link.Contact != "evelyn@example.test" || link.Address != "9 Will Road" ||
		link.Capacity != "executor" || link.Source != LinkedPartySourceConfirmation ||
		link.ConfirmationReference != "CIVIL-DEATH-701" {
		t.Fatalf("auto-linked executor = %+v", link)
	}
}

func e4eRepeatDeathVerification(t *testing.T, s *testServer, tin, caseRef, deathDate string) {
	t.Helper()
	verifyBody := mustJSON(t, map[string]any{
		"revision": 1, "ground": GroundDeath, "event_date": deathDate,
	})
	repeat := s.request(t, tokenMakerA, http.MethodPost,
		deregistrationVerificationPath(tin, caseRef), verifyBody, "")
	assertStatus(t, repeat, http.StatusOK)
	repeated := decodeDeregistrationVerification(t, repeat)
	if len(repeated.LinkedParties) != 1 || repeated.LinkedParties[0].Role != LinkedPartyRoleExecutor {
		t.Fatalf("repeated verification linked parties = %+v", repeated.LinkedParties)
	}
	e4eAssertExecutorLinked(t, s, caseRef)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM case_linked_party WHERE case_reference = $1`, caseRef); got != 1 {
		t.Fatalf("party links after repeat = %d, want 1", got)
	}
}

func e4eApproveDeath(t *testing.T, s *testServer, tin, caseRef string) {
	t.Helper()
	approved := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, caseRef, "approve"),
		actionBody(t, 1, "death confirmed"), "")
	assertStatus(t, approved, http.StatusOK)
	view := decodeTaxpayerStatusView(t, approved)
	if view.Status != TaxpayerStatusDeceased || view.TerminalOutcome != TerminalOutcomeDeath ||
		view.Request == nil || view.Request.TerminalOutcome != TerminalOutcomeDeath {
		t.Fatalf("approved death view = %+v", view)
	}
}

func TestE4eCase1ConfirmedDeathAutoLinksExecutor(t *testing.T) {
	t.Parallel()
	adapter := e4eConfirmedDeathAdapter()
	s := newTestServerWith(t, WithGroundVerificationAdapter(adapter))
	app := approveBusiness(t, s, "000000701", "Gale", "Grove", "100000.00", []any{})
	deathDate := "2026-05-04"

	statusReq := e4eProposeConfirmedDeath(t, s, app.Taxpayer.TIN, deathDate)
	if adapter.queryCount() != 1 || adapter.queries[0].Ground != GroundDeath ||
		adapter.queries[0].TIN != app.Taxpayer.TIN {
		t.Fatalf("adapter queries = %+v, want one death query for %s", adapter.queries, app.Taxpayer.TIN)
	}
	e4eAssertExecutorLinked(t, s, statusReq.Reference)
	e4eRepeatDeathVerification(t, s, app.Taxpayer.TIN, statusReq.Reference, deathDate)
	e4eApproveDeath(t, s, app.Taxpayer.TIN, statusReq.Reference)
	e4eAssertExecutorLinked(t, s, statusReq.Reference)
}

func e4eProposeLiquidationBlocked(t *testing.T, s *testServer, tin, today string) TaxpayerStatusRequest {
	t.Helper()
	propose := proposeWithVerification(t, s, tin, TaxpayerStatusDeregistered,
		"LIQPETITION-702", today, map[string]any{
			"ground": GroundLiquidation, "event_date": today,
		})
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	if statusReq.VerificationState != VerificationOutcomeBlockedMissingProof ||
		!slicesContains(statusReq.MissingProofs, ProofLiquidatorCertificate) ||
		statusReq.TerminalOutcome != TerminalOutcomeLiquidated {
		t.Fatalf("liquidation proposal = %+v", statusReq)
	}
	return statusReq
}

func e4eAssertPositiveFlagRejected(t *testing.T, s *testServer, tin, caseRef string) {
	t.Helper()
	flagBody := mustJSON(t, map[string]any{
		"revision": 1, "ground": GroundLiquidation,
		"register_confirmed": true, "register_reference": "POSITIVE-FLAG-702",
	})
	flagRec := s.request(t, tokenMakerA, http.MethodPost,
		deregistrationVerificationPath(tin, caseRef), flagBody, "")
	assertStatus(t, flagRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, flagRec).Errors, "/register_confirmed"); !ok || issue.Reason != reasonNotAllowed {
		t.Fatalf("positive flag problem = %+v", decodeProblem(t, flagRec).Errors)
	}
}

func e4eAssertLiquidationMissingProof(t *testing.T, s *testServer, tin, caseRef string) {
	t.Helper()
	err := e4eApprovalError(t, s, tin, caseRef)
	var missingErr *MissingProofError
	if !errors.Is(err, ErrDeregistrationProofMissing) || !errors.As(err, &missingErr) ||
		missingErr.Ground != GroundLiquidation ||
		!slicesContains(missingErr.MissingProofs, ProofLiquidatorCertificate) ||
		!strings.Contains(err.Error(), ProofLiquidatorCertificate) {
		t.Fatalf("liquidation approval error = %v", err)
	}
}

func e4eAttachLiquidatorCertificate(t *testing.T, s *testServer, tin, caseRef, today string) {
	t.Helper()
	certificate := mustJSON(t, map[string]any{
		"revision": 1, "ground": GroundLiquidation,
		"evidence": []any{map[string]any{
			"kind": ProofLiquidatorCertificate, "reference": "LIQCERT-702",
			"issuer": "Company Register", "issue_date": today,
		}},
	})
	certRec := s.request(t, tokenMakerA, http.MethodPost,
		deregistrationVerificationPath(tin, caseRef), certificate, "")
	assertStatus(t, certRec, http.StatusOK)
	verification := decodeDeregistrationVerification(t, certRec)
	if verification.Outcome != VerificationOutcomeConfirmed ||
		len(verification.MissingProofs) != 0 || len(verification.Evidence) != 1 ||
		verification.Evidence[0].Kind != ProofLiquidatorCertificate ||
		verification.Evidence[0].Reference != "LIQCERT-702" ||
		verification.Evidence[0].Issuer != "Company Register" ||
		verification.Evidence[0].IssueDate != today ||
		verification.Evidence[0].State != EvidenceStateVerified ||
		!verification.Evidence[0].Verified {
		t.Fatalf("liquidator certificate verification = %+v", verification)
	}
}

func e4eAssertLiquidationApprovedAndDistinct(t *testing.T, s *testServer, tin, caseRef string) {
	t.Helper()
	approved := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, caseRef, "approve"),
		actionBody(t, 1, "liquidator certificate verified"), "")
	assertStatus(t, approved, http.StatusOK)
	view := decodeTaxpayerStatusView(t, approved)
	if view.Status != TaxpayerStatusDeregistered || view.TerminalOutcome != TerminalOutcomeLiquidated ||
		view.Request == nil || view.Request.TerminalOutcome != TerminalOutcomeLiquidated {
		t.Fatalf("approved liquidation view = %+v", view)
	}
	if got := scalarString(t, s.store,
		`SELECT terminal_outcome FROM taxpayer_status_request WHERE reference = $1`,
		caseRef); got != TerminalOutcomeLiquidated {
		t.Fatalf("persisted request outcome = %q, want %q", got, TerminalOutcomeLiquidated)
	}
	if got := scalarString(t, s.store,
		`SELECT terminal_outcome FROM deregistration_ground_verification WHERE case_reference = $1`,
		caseRef); got != TerminalOutcomeLiquidated {
		t.Fatalf("persisted verification outcome = %q, want %q", got, TerminalOutcomeLiquidated)
	}
	if TerminalOutcomeLiquidated == TerminalOutcomeClosure ||
		TerminalOutcomeLiquidated == TerminalOutcomeDeath {
		t.Fatal("liquidated outcome collapsed into closure or death")
	}
	if terminalOutcomeForGround(GroundClosure) != TerminalOutcomeClosure ||
		terminalOutcomeForGround(GroundDeath) != TerminalOutcomeDeath ||
		terminalOutcomeForGround(GroundLiquidation) != TerminalOutcomeLiquidated {
		t.Fatal("terminal outcome mapping does not distinguish closure, death and liquidated")
	}
}

func TestE4eCase2LiquidationRequiresLiquidatorCertificateAndClosesLiquidated(t *testing.T) {
	t.Parallel()
	s := newTestServerWith(t, WithGroundVerificationAdapter(e4eNotFoundStub()))
	org := approveNewProfile(t, s, "organisation", validOrganisation())
	today := fixedInstant.Format("2006-01-02")

	statusReq := e4eProposeLiquidationBlocked(t, s, org.Taxpayer.TIN, today)
	e4eAssertPositiveFlagRejected(t, s, org.Taxpayer.TIN, statusReq.Reference)
	e4eAssertLiquidationMissingProof(t, s, org.Taxpayer.TIN, statusReq.Reference)
	e4eAttachLiquidatorCertificate(t, s, org.Taxpayer.TIN, statusReq.Reference, today)
	e4eAssertLiquidationApprovedAndDistinct(t, s, org.Taxpayer.TIN, statusReq.Reference)
}

func TestE4eCase3PermanentEmigrationRequiresDocumentaryProof(t *testing.T) {
	t.Parallel()
	adapter := e4eNotFoundStub()
	s := newTestServerWith(t, WithGroundVerificationAdapter(adapter))
	app := approveBusiness(t, s, "000000703", "Mira", "Mead", "100000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")

	propose := proposeWithVerification(t, s, tin, TaxpayerStatusDeregistered,
		"EMIG-703", today, map[string]any{
			"ground": GroundPermanentEmigration, "event_date": today,
		})
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	if statusReq.VerificationState != VerificationOutcomeBlockedMissingProof ||
		!slicesContains(statusReq.MissingProofs, ProofPermanentEmigration) {
		t.Fatalf("emigration proposal = %+v", statusReq)
	}

	err := e4eApprovalError(t, s, tin, statusReq.Reference)
	var missingErr *MissingProofError
	if !errors.Is(err, ErrDeregistrationProofMissing) || !errors.As(err, &missingErr) ||
		missingErr.Ground != GroundPermanentEmigration ||
		!slicesContains(missingErr.MissingProofs, ProofPermanentEmigration) ||
		!strings.Contains(err.Error(), ProofPermanentEmigration) {
		t.Fatalf("emigration approval error = %v", err)
	}

	evidenceBody := e4eEvidenceBody(t, GroundPermanentEmigration, map[string]any{
		"kind": ProofPermanentEmigration, "reference": "EXIT-703",
		"issuer": "Border Authority", "issue_date": today,
	})
	evidenceRec := s.request(t, tokenMakerA, http.MethodPost,
		deregistrationVerificationPath(tin, statusReq.Reference), evidenceBody, "")
	assertStatus(t, evidenceRec, http.StatusOK)
	verification := decodeDeregistrationVerification(t, evidenceRec)
	if verification.Outcome != VerificationOutcomeConfirmed ||
		len(verification.MissingProofs) != 0 || len(verification.Evidence) != 1 ||
		verification.Evidence[0].Kind != ProofPermanentEmigration ||
		!verification.Evidence[0].Verified {
		t.Fatalf("emigration evidence verification = %+v", verification)
	}

	approved := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "emigration proof verified"), "")
	assertStatus(t, approved, http.StatusOK)
	view := decodeTaxpayerStatusView(t, approved)
	if view.Status != TaxpayerStatusDeregistered || view.TerminalOutcome != TerminalOutcomeClosure {
		t.Fatalf("approved emigration view = %+v", view)
	}
	if got := scalarString(t, s.store,
		`SELECT terminal_outcome FROM taxpayer_status_request WHERE reference = $1`,
		statusReq.Reference); got != TerminalOutcomeClosure {
		t.Fatalf("persisted emigration outcome = %q, want closure", got)
	}
}

func TestE4eAdapterResults(t *testing.T) {
	t.Parallel()
	for _, status := range []GroundVerificationStatus{
		GroundConfirmationNotConfirmed, GroundConfirmationNotFound, GroundConfirmationUnavailable,
	} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()
			adapter := &e4eAdapterStub{result: GroundVerificationResult{Status: status, Reason: "no confirmation"}}
			s := newTestServerWith(t, WithGroundVerificationAdapter(adapter))
			app := approveBusiness(t, s, "000000704", "Nora", "North", "100000.00", []any{})
			today := fixedInstant.Format("2006-01-02")
			propose := proposeWithVerification(t, s, app.Taxpayer.TIN, TaxpayerStatusDeceased,
				"DEATH-704", today, map[string]any{
					"ground": GroundDeath, "event_date": today,
				})
			assertStatus(t, propose, http.StatusOK)
			statusReq := decodeTaxpayerStatusRequest(t, propose)
			if statusReq.VerificationState != VerificationOutcomeBlockedMissingProof ||
				!slicesContains(statusReq.MissingProofs, ProofDeathCertificate) {
				t.Fatalf("%s proposal = %+v", status, statusReq)
			}
			if got := scalarString(t, s.store,
				`SELECT adapter_status FROM deregistration_ground_verification WHERE case_reference = $1`,
				statusReq.Reference); got != string(status) {
				t.Fatalf("persisted adapter status = %q, want %q", got, status)
			}
			err := e4eApprovalError(t, s, app.Taxpayer.TIN, statusReq.Reference)
			var missingErr *MissingProofError
			if !errors.Is(err, ErrDeregistrationProofMissing) || !errors.As(err, &missingErr) ||
				missingErr.Ground != GroundDeath ||
				!slicesContains(missingErr.MissingProofs, ProofDeathCertificate) {
				t.Fatalf("%s approval error = %v", status, err)
			}
		})
	}
}

func TestE4eAdapterErrorIsReportedDistinctly(t *testing.T) {
	t.Parallel()
	adapter := e4eNotFoundStub()
	s := newTestServerWith(t, WithGroundVerificationAdapter(adapter))
	org := approveNewProfile(t, s, "organisation", validOrganisation())
	today := fixedInstant.Format("2006-01-02")
	propose := proposeWithVerification(t, s, org.Taxpayer.TIN, TaxpayerStatusDeregistered,
		"LIQPETITION-705", today, map[string]any{
			"ground": GroundLiquidation, "event_date": today,
		})
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)

	adapter.setError(errors.New("local verification source offline"))
	verify := s.request(t, tokenMakerA, http.MethodPost,
		deregistrationVerificationPath(org.Taxpayer.TIN, statusReq.Reference),
		mustJSON(t, map[string]any{"revision": 1, "ground": GroundLiquidation}), "")
	assertStatus(t, verify, http.StatusInternalServerError)
	if got := scalarString(t, s.store,
		`SELECT adapter_status FROM deregistration_ground_verification WHERE case_reference = $1`,
		statusReq.Reference); got != string(GroundConfirmationNotFound) {
		t.Fatalf("adapter error mutated verification status = %q", got)
	}
	approvalErr := e4eApprovalError(t, s, org.Taxpayer.TIN, statusReq.Reference)
	if approvalErr == nil || !strings.Contains(approvalErr.Error(), "local verification source offline") {
		t.Fatalf("approval adapter error = %v", approvalErr)
	}
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE tin = $1`,
		org.Taxpayer.TIN); got != TaxpayerStatusActive {
		t.Fatalf("status after adapter error = %q, want active", got)
	}
}

type e4eCallerFlagCase struct {
	name     string
	kind     string
	proposed string
	ground   string
	proof    string
}

func e4eCallerFlagCases() []e4eCallerFlagCase {
	return []e4eCallerFlagCase{
		{"death", "individual", TaxpayerStatusDeceased, GroundDeath, ProofDeathCertificate},
		{"liquidation", "organisation", TaxpayerStatusDeregistered, GroundLiquidation, ProofLiquidatorCertificate},
		{"dissolution", "organisation", TaxpayerStatusDeregistered, GroundDissolution, ProofDissolutionEvidence},
		{"closure", "individual", TaxpayerStatusDeregistered, GroundClosure, ProofClosureEvidence},
		{"permanent_emigration", "individual", TaxpayerStatusDeregistered, GroundPermanentEmigration, ProofPermanentEmigration},
	}
}

func e4eSeedCallerFlagParty(t *testing.T, s *testServer, kind string) string {
	t.Helper()
	if kind == "organisation" {
		return approveNewProfile(t, s, "organisation", validOrganisation()).Taxpayer.TIN
	}
	return approveBusiness(t, s, "000000706", "Olive", "Oak", "100000.00", []any{}).Taxpayer.TIN
}

func e4eAssertCallerFlagRefused(t *testing.T, s *testServer, tin, caseRef string,
	tc e4eCallerFlagCase) {
	t.Helper()
	flagBody := mustJSON(t, map[string]any{
		"revision": 1, "ground": tc.ground, "register_confirmed": true,
		"register_reference": "CALLER-FLAG",
	})
	flagRec := s.request(t, tokenMakerA, http.MethodPost,
		deregistrationVerificationPath(tin, caseRef), flagBody, "")
	assertStatus(t, flagRec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, flagRec).Errors, "/register_confirmed"); !ok || issue.Reason != reasonNotAllowed {
		t.Fatalf("%s flag issue = %+v", tc.name, decodeProblem(t, flagRec).Errors)
	}
}

func e4eRunCallerFlagCase(t *testing.T, tc e4eCallerFlagCase) {
	t.Helper()
	s := newTestServerWith(t, WithGroundVerificationAdapter(e4eNotFoundStub()))
	tin := e4eSeedCallerFlagParty(t, s, tc.kind)
	today := fixedInstant.Format("2006-01-02")
	propose := proposeWithVerification(t, s, tin, tc.proposed,
		"FLAG-"+tc.name, today, map[string]any{
			"ground": tc.ground, "event_date": today,
		})
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	if statusReq.VerificationState != VerificationOutcomeBlockedMissingProof ||
		!slicesContains(statusReq.MissingProofs, tc.proof) {
		t.Fatalf("%s proposal = %+v", tc.name, statusReq)
	}
	e4eAssertCallerFlagRefused(t, s, tin, statusReq.Reference, tc)
	err := e4eApprovalError(t, s, tin, statusReq.Reference)
	var missingErr *MissingProofError
	if !errors.Is(err, ErrDeregistrationProofMissing) || !errors.As(err, &missingErr) ||
		missingErr.Ground != tc.ground || !slicesContains(missingErr.MissingProofs, tc.proof) {
		t.Fatalf("%s approval error = %v", tc.name, err)
	}
}

func TestE4eCallerFlag(t *testing.T) {
	t.Parallel()
	for _, tc := range e4eCallerFlagCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e4eRunCallerFlagCase(t, tc)
		})
	}
}

func TestE4eUnrelatedEvidenceDoesNotUnblockApproval(t *testing.T) {
	t.Parallel()
	s := newTestServerWith(t, WithGroundVerificationAdapter(e4eNotFoundStub()))
	org := approveNewProfile(t, s, "organisation", validOrganisation())
	other := approveBusiness(t, s, "000000707", "Wren", "Willow", "100000.00", []any{})
	today := fixedInstant.Format("2006-01-02")
	propose := proposeWithVerification(t, s, org.Taxpayer.TIN, TaxpayerStatusDeregistered,
		"LIQPETITION-707", today, map[string]any{
			"ground": GroundLiquidation, "event_date": today,
		})
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)

	wrongKindBody := e4eEvidenceBody(t, GroundLiquidation, map[string]any{
		"kind": ProofDeathCertificate, "reference": "WRONG-KIND-707",
		"issuer": "Local Office", "issue_date": today,
	})
	wrongRec := s.request(t, tokenMakerA, http.MethodPost,
		deregistrationVerificationPath(org.Taxpayer.TIN, statusReq.Reference), wrongKindBody, "")
	assertStatus(t, wrongRec, http.StatusOK)
	wrong := decodeDeregistrationVerification(t, wrongRec)
	if wrong.Outcome != VerificationOutcomeBlockedMissingProof ||
		!slicesContains(wrong.MissingProofs, ProofLiquidatorCertificate) {
		t.Fatalf("wrong-kind verification = %+v", wrong)
	}
	err := e4eApprovalError(t, s, org.Taxpayer.TIN, statusReq.Reference)
	var missingErr *MissingProofError
	if !errors.As(err, &missingErr) ||
		!slicesContains(missingErr.MissingProofs, ProofLiquidatorCertificate) {
		t.Fatalf("wrong-kind approval error = %v", err)
	}

	// Evidence attached to another case never satisfies this case.
	otherPropose := proposeWithVerification(t, s, other.Taxpayer.TIN, TaxpayerStatusDeregistered,
		"CLOSE-707-B", today, map[string]any{
			"ground": GroundClosure, "event_date": today,
		})
	assertStatus(t, otherPropose, http.StatusOK)
	otherReq := decodeTaxpayerStatusRequest(t, otherPropose)
	rightKindBody := e4eEvidenceBody(t, GroundClosure, map[string]any{
		"kind": ProofClosureEvidence, "reference": "CLOSE-CERT-707",
		"issuer": "Local Office", "issue_date": today,
	})
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost,
		deregistrationVerificationPath(other.Taxpayer.TIN, otherReq.Reference), rightKindBody, ""),
		http.StatusOK)
	err = e4eApprovalError(t, s, org.Taxpayer.TIN, statusReq.Reference)
	if !errors.As(err, &missingErr) ||
		!slicesContains(missingErr.MissingProofs, ProofLiquidatorCertificate) {
		t.Fatalf("cross-case evidence approval error = %v", err)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM terminal_ground_evidence WHERE case_reference = $1 AND verified`,
		otherReq.Reference); got != 1 {
		t.Fatalf("other case verified evidence = %d, want 1", got)
	}
}

func TestE4eDissolutionRequiresSpecificProof(t *testing.T) {
	t.Parallel()
	s := newTestServerWith(t, WithGroundVerificationAdapter(e4eNotFoundStub()))
	org := approveNewProfile(t, s, "organisation", validOrganisation())
	today := fixedInstant.Format("2006-01-02")
	propose := proposeWithVerification(t, s, org.Taxpayer.TIN, TaxpayerStatusDeregistered,
		"DISS-708", today, map[string]any{
			"ground": GroundDissolution, "event_date": today,
		})
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	if statusReq.VerificationState != VerificationOutcomeBlockedMissingProof ||
		!slicesContains(statusReq.MissingProofs, ProofDissolutionEvidence) {
		t.Fatalf("dissolution proposal = %+v", statusReq)
	}

	wrong := e4eEvidenceBody(t, GroundDissolution, map[string]any{
		"kind": ProofClosureEvidence, "reference": "CLOSE-708",
		"issuer": "Local Office", "issue_date": today,
	})
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost,
		deregistrationVerificationPath(org.Taxpayer.TIN, statusReq.Reference), wrong, ""),
		http.StatusOK)
	err := e4eApprovalError(t, s, org.Taxpayer.TIN, statusReq.Reference)
	var missingErr *MissingProofError
	if !errors.As(err, &missingErr) || missingErr.Ground != GroundDissolution ||
		!slicesContains(missingErr.MissingProofs, ProofDissolutionEvidence) {
		t.Fatalf("dissolution approval error = %v", err)
	}

	right := e4eEvidenceBody(t, GroundDissolution, map[string]any{
		"kind": ProofDissolutionEvidence, "reference": "DISS-CERT-708",
		"issuer": "Company Register", "issue_date": today,
	})
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost,
		deregistrationVerificationPath(org.Taxpayer.TIN, statusReq.Reference), right, ""),
		http.StatusOK)
	approved := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(org.Taxpayer.TIN, statusReq.Reference, "approve"),
		actionBody(t, 1, "dissolution certificate verified"), "")
	assertStatus(t, approved, http.StatusOK)
	view := decodeTaxpayerStatusView(t, approved)
	if view.Status != TaxpayerStatusDeregistered || view.TerminalOutcome != TerminalOutcomeClosure {
		t.Fatalf("approved dissolution view = %+v", view)
	}
}

func TestE4eIncompleteEvidenceStaysAttachedUntilVerified(t *testing.T) {
	t.Parallel()
	s := newTestServerWith(t, WithGroundVerificationAdapter(e4eNotFoundStub()))
	org := approveNewProfile(t, s, "organisation", validOrganisation())
	today := fixedInstant.Format("2006-01-02")
	propose := proposeWithVerification(t, s, org.Taxpayer.TIN, TaxpayerStatusDeregistered,
		"LIQPETITION-709", today, map[string]any{
			"ground": GroundLiquidation, "event_date": today,
		})
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)

	incomplete := e4eEvidenceBody(t, GroundLiquidation, map[string]any{
		"kind": ProofLiquidatorCertificate, "reference": "LIQCERT-709",
	})
	rec := s.request(t, tokenMakerA, http.MethodPost,
		deregistrationVerificationPath(org.Taxpayer.TIN, statusReq.Reference), incomplete, "")
	assertStatus(t, rec, http.StatusOK)
	attached := decodeDeregistrationVerification(t, rec)
	if attached.Outcome != VerificationOutcomeBlockedMissingProof ||
		!slicesContains(attached.MissingProofs, ProofLiquidatorCertificate) ||
		len(attached.Evidence) != 1 || attached.Evidence[0].State != EvidenceStateAttached ||
		attached.Evidence[0].Verified {
		t.Fatalf("incomplete evidence verification = %+v", attached)
	}
	err := e4eApprovalError(t, s, org.Taxpayer.TIN, statusReq.Reference)
	var missingErr *MissingProofError
	if !errors.As(err, &missingErr) ||
		!slicesContains(missingErr.MissingProofs, ProofLiquidatorCertificate) {
		t.Fatalf("incomplete evidence approval error = %v", err)
	}

	complete := e4eEvidenceBody(t, GroundLiquidation, map[string]any{
		"kind": ProofLiquidatorCertificate, "reference": "LIQCERT-709",
		"issuer": "Company Register", "issue_date": today,
	})
	verifiedRec := s.request(t, tokenMakerA, http.MethodPost,
		deregistrationVerificationPath(org.Taxpayer.TIN, statusReq.Reference), complete, "")
	assertStatus(t, verifiedRec, http.StatusOK)
	verified := decodeDeregistrationVerification(t, verifiedRec)
	if verified.Outcome != VerificationOutcomeConfirmed || len(verified.Evidence) != 1 ||
		verified.Evidence[0].State != EvidenceStateVerified || !verified.Evidence[0].Verified ||
		verified.Evidence[0].Issuer != "Company Register" ||
		verified.Evidence[0].IssueDate != today {
		t.Fatalf("verified evidence = %+v", verified)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM terminal_ground_evidence WHERE case_reference = $1`,
		statusReq.Reference); got != 1 {
		t.Fatalf("evidence rows after idempotent reattach = %d, want 1", got)
	}
}

func TestE4eApprovalFailureLeavesNoPartialState(t *testing.T) {
	t.Parallel()
	s := newTestServerWith(t, WithGroundVerificationAdapter(e4eNotFoundStub()))
	org := approveNewProfile(t, s, "organisation", validOrganisation())
	today := fixedInstant.Format("2006-01-02")
	propose := proposeWithVerification(t, s, org.Taxpayer.TIN, TaxpayerStatusDeregistered,
		"LIQPETITION-710", today, map[string]any{
			"ground": GroundLiquidation, "event_date": today,
		})
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)

	before := scalarString(t, s.store,
		`SELECT status || ':' || COALESCE(to_char(archived_at, 'YYYY-MM-DD'), '') || ':' || closure_request
		 FROM taxpayer WHERE reference = $1`, org.TaxpayerRef)
	beforeCase := scalarString(t, s.store,
		`SELECT decision_state || ':' || COALESCE(to_char(decided_at AT TIME ZONE 'UTC', 'YYYY-MM-DD'), '') ||
		        ':' || COALESCE(to_char(effective_date, 'YYYY-MM-DD'), '') || ':' ||
		        verification_state || ':' || terminal_outcome || ':' || decision_reason
		 FROM taxpayer_status_request WHERE reference = $1`, statusReq.Reference)
	beforeVerification := scalarString(t, s.store,
		`SELECT reference || ':' || outcome || ':' || adapter_status
		 FROM deregistration_ground_verification WHERE case_reference = $1`, statusReq.Reference)

	blocked := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(org.Taxpayer.TIN, statusReq.Reference, "approve"),
		actionBody(t, 1, "liquidation review"), "")
	assertStatus(t, blocked, http.StatusConflict)
	if err := e4eApprovalError(t, s, org.Taxpayer.TIN, statusReq.Reference); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("approval error = %v, want conflict", err)
	}

	after := scalarString(t, s.store,
		`SELECT status || ':' || COALESCE(to_char(archived_at, 'YYYY-MM-DD'), '') || ':' || closure_request
		 FROM taxpayer WHERE reference = $1`, org.TaxpayerRef)
	afterCase := scalarString(t, s.store,
		`SELECT decision_state || ':' || COALESCE(to_char(decided_at AT TIME ZONE 'UTC', 'YYYY-MM-DD'), '') ||
		        ':' || COALESCE(to_char(effective_date, 'YYYY-MM-DD'), '') || ':' ||
		        verification_state || ':' || terminal_outcome || ':' || decision_reason
		 FROM taxpayer_status_request WHERE reference = $1`, statusReq.Reference)
	afterVerification := scalarString(t, s.store,
		`SELECT reference || ':' || outcome || ':' || adapter_status
		 FROM deregistration_ground_verification WHERE case_reference = $1`, statusReq.Reference)
	if before != after || beforeCase != afterCase || beforeVerification != afterVerification {
		t.Fatalf("blocked approval changed persisted state:\nbefore=%s|%s|%s\nafter=%s|%s|%s",
			before, beforeCase, beforeVerification, after, afterCase, afterVerification)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM deregistration_ground_verification WHERE case_reference = $1`,
		statusReq.Reference); got != 1 {
		t.Fatalf("verification rows after blocked approval = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM terminal_ground_evidence WHERE case_reference = $1`,
		statusReq.Reference); got != 0 {
		t.Fatalf("evidence rows after blocked approval = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM case_linked_party WHERE case_reference = $1`,
		statusReq.Reference); got != 0 {
		t.Fatalf("linked parties after blocked approval = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action IN ($2, $3)`,
		org.TaxpayerRef, ActionTaxpayerDeregistered, ActionTaxpayerClosureBlocked); got != 0 {
		t.Fatalf("terminal history rows after blocked approval = %d, want 0", got)
	}
}

func TestE4ePersistenceRoundTripsTerminalOutcomes(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000711", "Pia", "Pine", "100000.00", []any{})
	cases := []struct {
		reference string
		proposed  string
		outcome   string
	}{
		{"taxpayerstat-e4e-closure", TaxpayerStatusDeregistered, TerminalOutcomeClosure},
		{"taxpayerstat-e4e-death", TaxpayerStatusDeceased, TerminalOutcomeDeath},
		{"taxpayerstat-e4e-liquidated", TaxpayerStatusDeregistered, TerminalOutcomeLiquidated},
	}
	for _, item := range cases {
		record := TaxpayerStatusRequest{
			Reference: item.reference, Taxpayer: app.TaxpayerRef, TargetRevision: 1,
			PreviousState: TaxpayerStatusActive, ProposedState: item.proposed,
			Reason: "terminal outcome", Maker: "principal-maker-a",
			DecisionState: TypeStatusRequestApproved, DecidedBy: "principal-checker-a",
			TerminalOutcome: item.outcome, CreatedAt: fixedInstant, UpdatedAt: fixedInstant,
		}
		if err := insertTaxpayerStatusRequest(t.Context(), s.store, record); err != nil {
			t.Fatalf("insert %s: %v", item.outcome, err)
		}
		loaded, found, err := loadTaxpayerStatusRequest(t.Context(), s.store, item.reference, false)
		if err != nil || !found {
			t.Fatalf("load %s: found=%v err=%v", item.outcome, found, err)
		}
		if loaded.TerminalOutcome != item.outcome {
			t.Fatalf("round-tripped outcome = %q, want %q", loaded.TerminalOutcome, item.outcome)
		}
	}
	if latestTerminalOutcome(nil, nil) != "" {
		t.Fatal("empty terminal outcome history must be blank")
	}
	if got := latestTerminalOutcome(nil, []TaxpayerStatusRequest{
		{TerminalOutcome: TerminalOutcomeClosure},
		{TerminalOutcome: TerminalOutcomeLiquidated},
	}); got != TerminalOutcomeLiquidated {
		t.Fatalf("latest terminal outcome = %q, want liquidated", got)
	}
	if got := latestTerminalOutcome(&TaxpayerStatusRequest{TerminalOutcome: TerminalOutcomeDeath},
		[]TaxpayerStatusRequest{{TerminalOutcome: TerminalOutcomeClosure}}); got != TerminalOutcomeDeath {
		t.Fatalf("preferred terminal outcome = %q, want death", got)
	}
}

func TestE4eLocalGroundVerificationAdapterFixtures(t *testing.T) {
	t.Parallel()
	adapter := NewLocalGroundVerificationAdapter()
	result, err := adapter.VerifyGround(context.Background(), GroundVerificationQuery{
		TIN: "999999", Ground: GroundDeath,
	})
	if err != nil || result.Status != GroundConfirmationNotFound || result.Reason == "" {
		t.Fatalf("default adapter result = %+v, err = %v", result, err)
	}
	adapter.SeedResult("999999", GroundLiquidation, GroundVerificationResult{
		Status: GroundConfirmationUnavailable, Reason: "source unavailable",
	})
	result, err = adapter.VerifyGround(context.Background(), GroundVerificationQuery{
		TIN: "999999", Ground: GroundLiquidation,
	})
	if err != nil || result.Status != GroundConfirmationUnavailable ||
		result.Reason != "source unavailable" {
		t.Fatalf("seeded non-confirmed result = %+v, err = %v", result, err)
	}
	adapter.SeedConfirmation("999999", GroundDeath, GroundConfirmation{
		Issuer: "Civil Registry", ExternalReference: "DEATH-999", ConfirmedOn: "2026-05-05",
		Officials: []GroundOfficial{{Role: LinkedPartyRoleExecutor, Name: "Exec", Identifier: "EXEC-999"}},
	})
	result, err = adapter.VerifyGround(context.Background(), GroundVerificationQuery{
		TIN: "999999", Ground: GroundDeath,
	})
	if err != nil || result.Status != GroundConfirmationConfirmed || result.Confirmation == nil ||
		result.Confirmation.ExternalReference != "DEATH-999" ||
		len(result.Confirmation.Officials) != 1 ||
		result.Confirmation.Officials[0].Identifier != "EXEC-999" {
		t.Fatalf("seeded confirmed result = %+v, err = %v", result, err)
	}
	result.Confirmation.Officials[0].Identifier = "MUTATED"
	again, err := adapter.VerifyGround(context.Background(), GroundVerificationQuery{
		TIN: "999999", Ground: GroundDeath,
	})
	if err != nil || again.Confirmation == nil ||
		again.Confirmation.Officials[0].Identifier != "EXEC-999" {
		t.Fatalf("adapter did not return a copied confirmation: %+v, err = %v", again, err)
	}

	s := newTestServer(t)
	if _, ok := s.svc.groundVerification.(*LocalGroundVerificationAdapter); !ok {
		t.Fatalf("default service adapter = %T, want local adapter", s.svc.groundVerification)
	}
	WithGroundVerificationAdapter(nil)(s.svc)
	if _, ok := s.svc.groundVerification.(*LocalGroundVerificationAdapter); !ok {
		t.Fatal("nil adapter option replaced the local adapter")
	}
}

func slicesContains(values []string, want string) bool {
	return slices.Contains(values, want)
}
