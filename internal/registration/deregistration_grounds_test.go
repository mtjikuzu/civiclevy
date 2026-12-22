package registration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
)

func deregistrationVerificationPath(tin, request string) string {
	return taxpayerStatusRequestsPath(tin) + "/" + request + "/verification"
}

func decodeDeregistrationVerification(t *testing.T, rec *httptest.ResponseRecorder) DeregistrationGroundVerification {
	t.Helper()
	var verification DeregistrationGroundVerification
	if err := json.Unmarshal(rec.Body.Bytes(), &verification); err != nil {
		t.Fatalf("decode deregistration verification body %q: %v", rec.Body.String(), err)
	}
	return verification
}

func boolPointer(value bool) *bool {
	return &value
}

func documentaryClosureVerification(reference, eventDate string) map[string]any {
	return map[string]any{
		"source":              VerificationSourceDocumentary,
		"evidence_items":      []string{ProofClosureEvidence},
		"evidence_references": []string{reference},
		"event_date":          eventDate,
	}
}

func e4aCheckerPrincipal() auth.Principal {
	return auth.Principal{
		ID:      domain.PrincipalID("principal-checker-a"),
		Roles:   []auth.Role{auth.RoleChecker},
		Office:  auth.Office("A"),
		Offices: []auth.Office{"A"},
	}
}

func e4aOwnerPrincipal() auth.Principal {
	return auth.Principal{
		ID:    domain.PrincipalID("principal-owner"),
		Roles: []auth.Role{auth.RoleApplicant},
	}
}

func proposeWithVerification(t *testing.T, s *testServer, tin, proposed, supporting,
	eventDate string, verification map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	extra := map[string]any{
		"supporting_reference": supporting,
		"event_date":           eventDate,
	}
	if verification != nil {
		extra["verification"] = verification
	}
	return s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeStatusBody(t, 1, proposed, "terminal grounds", extra), "")
}

func TestE4aCase1MissingLiquidator(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	org := approveNewProfile(t, s, "organisation", validOrganisation())
	tin := org.Taxpayer.TIN
	ref := org.TaxpayerRef
	today := fixedInstant.Format("2006-01-02")

	propose := proposeWithVerification(t, s, tin, TaxpayerStatusDeregistered, "LIQPETITION01", today, nil)
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	e4aAssertMissingLiquidatorCaptured(t, statusReq)
	e4aAssertMissingLiquidatorPersisted(t, s, statusReq)
	e4aAssertMissingLiquidatorVerificationReload(t, s, tin, statusReq)
	e4aAssertBlockedApprovalErrors(t, s, tin, statusReq)
	e4aAssertBlockedHTTPAndStatusView(t, s, tin, statusReq)
	e4aConfirmLiquidationProceeds(t, s, tin, ref, today, statusReq)
}

func e4aAssertMissingLiquidatorCaptured(t *testing.T, statusReq TaxpayerStatusRequest) {
	t.Helper()
	if statusReq.VerificationState != VerificationOutcomeBlockedMissingProof ||
		!slices.Contains(statusReq.MissingProofs, ProofLiquidatorCertificate) {
		t.Fatalf("captured liquidation verification = %+v", statusReq)
	}
	if !statusReq.GroundsBlocked() || statusReq.GroundsCanProceed() {
		t.Fatal("missing liquidator certificate must leave the case blocked")
	}
}

func e4aAssertMissingLiquidatorPersisted(t *testing.T, s *testServer, statusReq TaxpayerStatusRequest) {
	t.Helper()
	if got := scalarString(t, s.store,
		`SELECT verification_state FROM taxpayer_status_request WHERE reference = $1`, statusReq.Reference); got != VerificationOutcomeBlockedMissingProof {
		t.Fatalf("persisted case verification state = %q", got)
	}
	if got := scalarString(t, s.store,
		`SELECT array_to_string(missing_proofs, ',') FROM taxpayer_status_request WHERE reference = $1`, statusReq.Reference); got != ProofLiquidatorCertificate {
		t.Fatalf("persisted case missing proofs = %q", got)
	}
	if got := scalarString(t, s.store,
		`SELECT outcome FROM deregistration_ground_verification WHERE case_reference = $1`, statusReq.Reference); got != VerificationOutcomeBlockedMissingProof {
		t.Fatalf("persisted verification outcome = %q", got)
	}
}

func e4aAssertMissingLiquidatorVerificationReload(t *testing.T, s *testServer, tin string, statusReq TaxpayerStatusRequest) {
	t.Helper()
	reloaded := decodeDeregistrationVerification(t, s.request(t, tokenOwner, http.MethodGet,
		deregistrationVerificationPath(tin, statusReq.Reference), "", ""))
	if reloaded.Outcome != VerificationOutcomeBlockedMissingProof ||
		reloaded.Ground != GroundLiquidation ||
		reloaded.Source != VerificationSourceDocumentary ||
		!slices.Contains(reloaded.MissingProofs, ProofLiquidatorCertificate) {
		t.Fatalf("reloaded verification = %+v", reloaded)
	}
	foundDetail := false
	for _, detail := range reloaded.MissingProofDetails {
		if detail.Code == ProofLiquidatorCertificate && strings.Contains(detail.Name, "liquidator certificate") {
			foundDetail = true
		}
	}
	if !foundDetail {
		t.Fatalf("missing proof details = %+v, want liquidator certificate checklist entry", reloaded.MissingProofDetails)
	}
}

func e4aAssertBlockedApprovalErrors(t *testing.T, s *testServer, tin string, statusReq TaxpayerStatusRequest) {
	t.Helper()
	_, err := s.svc.ApproveTaxpayerStatus(t.Context(), e4aCheckerPrincipal(), "req-e4a-blocked",
		tin, statusReq.Reference, TaxpayerStatusDecisionRequest{
			Revision: stringInt(1), Reason: stringPtr("closure review"),
		})
	if !errors.Is(err, ErrDeregistrationProofMissing) {
		t.Fatalf("approve blocked error = %v, want ErrDeregistrationProofMissing", err)
	}
	var missingErr *MissingProofError
	if !errors.As(err, &missingErr) || !slices.Contains(missingErr.MissingProofs, ProofLiquidatorCertificate) ||
		missingErr.Ground != GroundLiquidation {
		t.Fatalf("missing proof error = %+v", missingErr)
	}
}

func e4aAssertBlockedHTTPAndStatusView(t *testing.T, s *testServer, tin string, statusReq TaxpayerStatusRequest) {
	t.Helper()
	blockedHTTP := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "closure review"), "")
	assertStatus(t, blockedHTTP, http.StatusConflict)
	problem := decodeProblem(t, blockedHTTP)
	foundProblemProof := false
	for _, issue := range problem.Errors {
		if issue.Pointer == "/missing_proofs" && strings.Contains(issue.Detail, ProofLiquidatorCertificate) {
			foundProblemProof = true
		}
	}
	if !foundProblemProof {
		t.Fatalf("blocked problem errors = %+v", problem.Errors)
	}
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE tin = $1`, tin); got != TaxpayerStatusActive {
		t.Fatalf("taxpayer status after blocked liquidation = %q", got)
	}
	if got := scalarString(t, s.store,
		`SELECT decision_state FROM taxpayer_status_request WHERE reference = $1`, statusReq.Reference); got != TypeStatusRequestPending {
		t.Fatalf("case decision state after blocked liquidation = %q", got)
	}
	view := decodeTaxpayerStatusView(t, s.request(t, tokenOwner, http.MethodGet, taxpayerStatusPath(tin), "", ""))
	if len(view.StatusRequests) != 1 ||
		view.StatusRequests[0].VerificationState != VerificationOutcomeBlockedMissingProof ||
		!slices.Contains(view.StatusRequests[0].MissingProofs, ProofLiquidatorCertificate) {
		t.Fatalf("reloaded status view after block = %+v", view.StatusRequests)
	}
}

// e4aConfirmLiquidationProceeds covers the positive control: a local
// verification-adapter confirmation allows the same pending case to proceed
// without a liquidator certificate.
func e4aConfirmLiquidationProceeds(t *testing.T, s *testServer, tin, ref, today string, statusReq TaxpayerStatusRequest) {
	t.Helper()
	adapter, ok := s.svc.groundVerification.(*LocalGroundVerificationAdapter)
	if !ok {
		t.Fatal("default ground verification adapter is not local")
	}
	adapter.SeedConfirmation(tin, GroundLiquidation, GroundConfirmation{
		Issuer: "Company Register", ExternalReference: "COMPANY-REG-501", ConfirmedOn: today,
		Officials: []GroundOfficial{{
			Role: LinkedPartyRoleLiquidator, Name: "Lena Liquidator",
			Identifier: "LIQ-501", Capacity: "liquidator",
		}},
	})
	registerBody := mustJSON(t, map[string]any{
		"revision": 1,
		"ground":   GroundLiquidation,
		"source":   VerificationSourceRegister,
	})
	confirmRec := s.request(t, tokenMakerA, http.MethodPost,
		deregistrationVerificationPath(tin, statusReq.Reference), registerBody, "")
	assertStatus(t, confirmRec, http.StatusOK)
	confirmed := decodeDeregistrationVerification(t, confirmRec)
	if confirmed.Outcome != VerificationOutcomeConfirmed || len(confirmed.MissingProofs) != 0 ||
		confirmed.Ground != GroundLiquidation || confirmed.Source != VerificationSourceRegister ||
		confirmed.RegisterConfirmed == nil || !*confirmed.RegisterConfirmed ||
		confirmed.RegisterReference != "COMPANY-REG-501" ||
		confirmed.ConfirmationIssuer != "Company Register" ||
		confirmed.ConfirmationReference != "COMPANY-REG-501" {
		t.Fatalf("register-confirmed verification = %+v", confirmed)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM deregistration_ground_verification WHERE case_reference = $1`, statusReq.Reference); got != 1 {
		t.Fatalf("verification rows after confirmation = %d, want 1", got)
	}
	if got := scalarString(t, s.store,
		`SELECT verification_state FROM taxpayer_status_request WHERE reference = $1`, statusReq.Reference); got != VerificationOutcomeConfirmed {
		t.Fatalf("case verification state after confirmation = %q", got)
	}

	approved := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "liquidation confirmed"), "")
	assertStatus(t, approved, http.StatusOK)
	approvedView := decodeTaxpayerStatusView(t, approved)
	if approvedView.Status != TaxpayerStatusDeregistered || !approvedView.Archived {
		t.Fatalf("approved liquidation view = %+v", approvedView)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM deregistration_ground_verification WHERE case_reference = $1`, statusReq.Reference); got != 1 {
		t.Fatalf("verification rows after approval = %d, want 1", got)
	}
	if got := scalarString(t, s.store,
		`SELECT verification_state FROM taxpayer_status_request WHERE reference = $1`, statusReq.Reference); got != VerificationOutcomeConfirmed {
		t.Fatalf("persisted confirmed state after approval = %q", got)
	}
	if got := scalarString(t, s.store, `SELECT closure_request FROM taxpayer WHERE reference = $1`, ref); got != statusReq.Reference {
		t.Fatalf("closure request = %q, want %q", got, statusReq.Reference)
	}
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost,
		deregistrationVerificationPath(tin, statusReq.Reference), registerBody, ""), http.StatusConflict)
}

func TestE4aCase2ConfirmedDeath(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000601", "Gale", "Grove", "100000.00", []any{})
	tin := app.Taxpayer.TIN
	ref := app.TaxpayerRef
	deathDate := "2026-05-04"

	propose := proposeWithVerification(t, s, tin, TaxpayerStatusDeceased, "DEATH-601", deathDate, nil)
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	if statusReq.ProposedState != TaxpayerStatusDeceased || statusReq.EventDate != deathDate {
		t.Fatalf("death proposal = %+v", statusReq)
	}
	if statusReq.VerificationState == "" {
		t.Fatalf("death proposal verification state missing: %+v", statusReq)
	}

	verification, verifyBody := e4aConfirmDeathVerification(t, s, tin, ref, deathDate, statusReq)
	e4aAssertRepeatedDeathVerificationRetained(t, s, app, deathDate, statusReq, verification, verifyBody)
	e4aAssertDeathApprovalAndRows(t, s, app, tin, ref, deathDate, statusReq)
}

func e4aConfirmDeathVerification(t *testing.T, s *testServer, tin, ref, deathDate string, statusReq TaxpayerStatusRequest) (DeregistrationGroundVerification, string) {
	t.Helper()
	adapter, ok := s.svc.groundVerification.(*LocalGroundVerificationAdapter)
	if !ok {
		t.Fatal("default ground verification adapter is not local")
	}
	adapter.SeedConfirmation(tin, GroundDeath, GroundConfirmation{
		Issuer: "Civil Registry", ExternalReference: "CIVIL-DEATH-601",
		ConfirmedOn: deathDate, EventDate: deathDate,
		Officials: []GroundOfficial{{
			Role: LinkedPartyRoleExecutor, Name: "Gale Executor",
			Contact: "exec@example.test", Address: "1 Executor Way",
			Identifier: "EXEC-REF-601", Capacity: "executor",
		}},
	})
	verifyBody := mustJSON(t, map[string]any{
		"revision":   1,
		"ground":     GroundDeath,
		"source":     VerificationSourceRegister,
		"event_date": deathDate,
	})
	verifyRec := s.request(t, tokenMakerA, http.MethodPost,
		deregistrationVerificationPath(tin, statusReq.Reference), verifyBody, "")
	assertStatus(t, verifyRec, http.StatusOK)
	verification := decodeDeregistrationVerification(t, verifyRec)
	if verification.Outcome != VerificationOutcomeConfirmed || len(verification.MissingProofs) != 0 ||
		verification.EventDate != deathDate || verification.ExecutorReference != "EXEC-REF-601" ||
		verification.TIN != tin || verification.Taxpayer != ref ||
		verification.CaseReference != statusReq.Reference || verification.Ground != GroundDeath ||
		verification.ConfirmationIssuer != "Civil Registry" ||
		verification.ConfirmationReference != "CIVIL-DEATH-601" ||
		len(verification.LinkedParties) != 1 || verification.LinkedParties[0].Role != LinkedPartyRoleExecutor {
		t.Fatalf("confirmed death verification = %+v", verification)
	}
	return verification, verifyBody
}

// e4aAssertRepeatedDeathVerificationRetained verifies that repeating the same
// verification updates the retained record and never creates a duplicate for
// the case.
func e4aAssertRepeatedDeathVerificationRetained(t *testing.T, s *testServer, app Application, deathDate string,
	statusReq TaxpayerStatusRequest, verification DeregistrationGroundVerification, verifyBody string) {
	t.Helper()
	tin := app.Taxpayer.TIN
	repeatRec := s.request(t, tokenMakerA, http.MethodPost,
		deregistrationVerificationPath(tin, statusReq.Reference), verifyBody, "")
	assertStatus(t, repeatRec, http.StatusOK)
	repeat := decodeDeregistrationVerification(t, repeatRec)
	if repeat.Reference != verification.Reference {
		t.Fatalf("repeated verification reference = %q, want %q", repeat.Reference, verification.Reference)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM case_linked_party WHERE case_reference = $1 AND role = $2`,
		statusReq.Reference, LinkedPartyRoleExecutor); got != 1 {
		t.Fatalf("executor party links after repeated verification = %d, want 1", got)
	}
	reloaded := decodeDeregistrationVerification(t, s.request(t, tokenOwner, http.MethodGet,
		deregistrationVerificationPath(tin, statusReq.Reference), "", ""))
	if reloaded.Outcome != VerificationOutcomeConfirmed ||
		reloaded.EventDate != deathDate || reloaded.ExecutorReference != "EXEC-REF-601" ||
		reloaded.TIN != tin || reloaded.Taxpayer != app.TaxpayerRef ||
		reloaded.CaseReference != statusReq.Reference || len(reloaded.LinkedParties) != 1 {
		t.Fatalf("reloaded death verification = %+v", reloaded)
	}
	e4aAssertStoredDeathVerification(t, s, tin, deathDate, statusReq)
}

func e4aAssertStoredDeathVerification(t *testing.T, s *testServer, tin, deathDate string, statusReq TaxpayerStatusRequest) {
	t.Helper()
	if got := scalarString(t, s.store,
		`SELECT COALESCE(to_char(event_date, 'YYYY-MM-DD'), '') FROM deregistration_ground_verification WHERE case_reference = $1`,
		statusReq.Reference); got != deathDate {
		t.Fatalf("stored verification event date = %q, want %q", got, deathDate)
	}
	if got := scalarString(t, s.store,
		`SELECT executor_reference || ':' || tin FROM deregistration_ground_verification WHERE case_reference = $1`,
		statusReq.Reference); got != "EXEC-REF-601:"+tin {
		t.Fatalf("stored executor/tin = %q", got)
	}
}

func e4aAssertDeathApprovalAndRows(t *testing.T, s *testServer, app Application, tin, ref, deathDate string, statusReq TaxpayerStatusRequest) {
	t.Helper()
	approved := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "death confirmed"), "")
	assertStatus(t, approved, http.StatusOK)
	view := decodeTaxpayerStatusView(t, approved)
	if view.Status != TaxpayerStatusDeceased || view.TIN != tin ||
		view.TerminalEventDate != deathDate {
		t.Fatalf("approved death view = %+v", view)
	}
	if view.Request == nil || view.Request.VerificationState != VerificationOutcomeConfirmed ||
		len(view.Request.MissingProofs) != 0 {
		t.Fatalf("approved death request = %+v", view.Request)
	}
	e4aAssertDeathRows(t, s, app.Party, tin, ref, statusReq)
}

func e4aAssertDeathRows(t *testing.T, s *testServer, party, tin, ref string, statusReq TaxpayerStatusRequest) {
	t.Helper()
	if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 1 {
		t.Fatalf("taxpayer rows after death confirmation = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM taxpayer WHERE party = $1 AND tin = $2 AND status = $3`,
		party, tin, TaxpayerStatusDeceased); got != 1 {
		t.Fatalf("same-TIN deceased taxpayer rows = %d, want 1", got)
	}
	if got := scalarString(t, s.store, `SELECT tin FROM taxpayer WHERE reference = $1`, ref); got != tin {
		t.Fatalf("taxpayer TIN changed to %q, want %q", got, tin)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM deregistration_ground_verification WHERE case_reference = $1`, statusReq.Reference); got != 1 {
		t.Fatalf("verification rows for death case = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM taxpayer_status_request WHERE taxpayer = $1`, ref); got != 1 {
		t.Fatalf("status requests for death case = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM taxpayer_status_request WHERE taxpayer = $1 AND proposed_state = $2`,
		ref, TaxpayerStatusDeceased); got != 1 {
		t.Fatalf("deceased status requests for taxpayer = %d, want 1", got)
	}
}

func TestE4aSupportingLiquidator(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	org := approveNewProfile(t, s, "organisation", validOrganisation())
	tin := org.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")

	propose := proposeWithVerification(t, s, tin, TaxpayerStatusDeregistered, "LIQPETITION02", today, nil)
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	if statusReq.VerificationState != VerificationOutcomeBlockedMissingProof {
		t.Fatalf("proposal verification state = %q, want blocked", statusReq.VerificationState)
	}

	certificateBody := mustJSON(t, map[string]any{
		"revision":            1,
		"ground":              GroundLiquidation,
		"source":              VerificationSourceDocumentary,
		"evidence_items":      []string{ProofLiquidatorCertificate},
		"evidence_references": []string{"LIQCERT-601"},
	})
	certRec := s.request(t, tokenMakerA, http.MethodPost,
		deregistrationVerificationPath(tin, statusReq.Reference), certificateBody, "")
	assertStatus(t, certRec, http.StatusOK)
	cert := decodeDeregistrationVerification(t, certRec)
	if cert.Outcome != VerificationOutcomeConfirmed || len(cert.MissingProofs) != 0 ||
		cert.Source != VerificationSourceDocumentary ||
		!slices.Contains(cert.EvidenceItems, ProofLiquidatorCertificate) ||
		!slices.Contains(cert.EvidenceReferences, "LIQCERT-601") {
		t.Fatalf("liquidator certificate verification = %+v", cert)
	}
	if got := scalarString(t, s.store,
		`SELECT array_to_string(missing_proofs, ',') FROM taxpayer_status_request WHERE reference = $1`,
		statusReq.Reference); got != "" {
		t.Fatalf("missing proofs after certificate = %q, want empty", got)
	}

	approved := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "liquidation certificate attached"), "")
	assertStatus(t, approved, http.StatusOK)
	if view := decodeTaxpayerStatusView(t, approved); view.Status != TaxpayerStatusDeregistered {
		t.Fatalf("approved liquidation view = %+v", view)
	}

	list, err := s.svc.ListDeregistrationVerifications(t.Context(), e4aOwnerPrincipal(), "req-e4a-list", tin)
	if err != nil {
		t.Fatalf("list deregistration verifications: %v", err)
	}
	if len(list) != 1 || list[0].Reference != cert.Reference ||
		list[0].Outcome != VerificationOutcomeConfirmed {
		t.Fatalf("listed verifications = %+v", list)
	}
	caseRead, err := s.svc.DeregistrationVerificationForCase(t.Context(), e4aOwnerPrincipal(),
		"req-e4a-read", tin, statusReq.Reference)
	if err != nil || caseRead.Reference != cert.Reference {
		t.Fatalf("read verification = %+v, err = %v", caseRead, err)
	}
}

func TestE4aSupportingChecklists(t *testing.T) {
	t.Parallel()
	t.Run("closure", r4aChecklistClosure)

	t.Run("death", r4aChecklistDeath)

	t.Run("death_cert", r4aChecklistDeathCert)
}

func r4aChecklistClosure(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000611", "Hale", "Heath", "100000.00", []any{})
	today := fixedInstant.Format("2006-01-02")
	propose := proposeWithVerification(t, s, app.Taxpayer.TIN, TaxpayerStatusDeregistered,
		"CLOSE-611", today, map[string]any{
			"ground":     GroundClosure,
			"source":     VerificationSourceDocumentary,
			"event_date": today,
			"reason":     "closure evidence not attached",
		})
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	if statusReq.VerificationState != VerificationOutcomeBlockedMissingProof ||
		!slices.Contains(statusReq.MissingProofs, ProofClosureEvidence) {
		t.Fatalf("closure missing-proof proposal = %+v", statusReq)
	}
	_, err := s.svc.ApproveTaxpayerStatus(t.Context(), e4aCheckerPrincipal(), "req-e4a-closure-blocked",
		app.Taxpayer.TIN, statusReq.Reference, TaxpayerStatusDecisionRequest{
			Revision: stringInt(1), Reason: stringPtr("closure review"),
		})
	if !errors.Is(err, ErrDeregistrationProofMissing) {
		t.Fatalf("closure approve error = %v", err)
	}
}

func r4aChecklistDeath(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000612", "Iris", "Island", "100000.00", []any{})
	deathDate := "2026-05-04"
	propose := proposeWithVerification(t, s, app.Taxpayer.TIN, TaxpayerStatusDeceased,
		"DEATH-612", deathDate, map[string]any{
			"ground":     GroundDeath,
			"source":     VerificationSourceDocumentary,
			"event_date": deathDate,
			"reason":     "death certificate not attached",
		})
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	if statusReq.VerificationState != VerificationOutcomeBlockedMissingProof ||
		!slices.Contains(statusReq.MissingProofs, ProofDeathCertificate) {
		t.Fatalf("death missing-proof proposal = %+v", statusReq)
	}
	reloaded := decodeDeregistrationVerification(t, s.request(t, tokenOwner, http.MethodGet,
		deregistrationVerificationPath(app.Taxpayer.TIN, statusReq.Reference), "", ""))
	if reloaded.EventDate != deathDate ||
		!slices.Contains(reloaded.MissingProofs, ProofDeathCertificate) {
		t.Fatalf("reloaded death missing proof = %+v", reloaded)
	}
}

func r4aChecklistDeathCert(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000613", "Jude", "Jetty", "100000.00", []any{})
	deathDate := "2026-05-04"
	propose := proposeWithVerification(t, s, app.Taxpayer.TIN, TaxpayerStatusDeceased,
		"DEATH-613", deathDate, map[string]any{
			"ground":              GroundDeath,
			"source":              VerificationSourceDocumentary,
			"evidence_items":      []string{ProofDeathCertificate},
			"evidence_references": []string{"DEATHCERT-613"},
			"event_date":          deathDate,
			"executor_reference":  "EXEC-REF-613",
		})
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	if statusReq.VerificationState != VerificationOutcomeConfirmed || len(statusReq.MissingProofs) != 0 {
		t.Fatalf("death certificate proposal = %+v", statusReq)
	}
	verification := decodeDeregistrationVerification(t, s.request(t, tokenOwner, http.MethodGet,
		deregistrationVerificationPath(app.Taxpayer.TIN, statusReq.Reference), "", ""))
	if verification.Outcome != VerificationOutcomeConfirmed ||
		verification.EventDate != deathDate || verification.ExecutorReference != "EXEC-REF-613" ||
		!slices.Contains(verification.EvidenceItems, ProofDeathCertificate) {
		t.Fatalf("nested death verification = %+v", verification)
	}
	approved := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(app.Taxpayer.TIN, statusReq.Reference, "approve"),
		actionBody(t, 1, "death certificate verified"), "")
	assertStatus(t, approved, http.StatusOK)
}

func TestE4aSupportingOutcomes(t *testing.T) {
	t.Parallel()
	t.Run("adapter not found requires documentary proof", r4aOutcomeAdapterNotFound)

	t.Run("caller rejected flag is not a register assertion", r4aOutcomeCallerRejectedFlag)

	t.Run("explicit_rej", r4aOutcomeExplicitRejection)
}

func r4aOutcomeAdapterNotFound(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	org := approveNewProfile(t, s, "organisation", validOrganisation())
	today := fixedInstant.Format("2006-01-02")
	propose := proposeWithVerification(t, s, org.Taxpayer.TIN, TaxpayerStatusDeregistered,
		"LIQPETITION-PENDING", today, map[string]any{
			"ground":     GroundLiquidation,
			"source":     VerificationSourceRegister,
			"event_date": today,
		})
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	if statusReq.VerificationState != VerificationOutcomeBlockedMissingProof ||
		!slices.Contains(statusReq.MissingProofs, ProofLiquidatorCertificate) ||
		statusReq.GroundsCanProceed() {
		t.Fatalf("proof-required verification proposal = %+v", statusReq)
	}
	_, err := s.svc.ApproveTaxpayerStatus(t.Context(), e4aCheckerPrincipal(), "req-e4a-pending",
		org.Taxpayer.TIN, statusReq.Reference, TaxpayerStatusDecisionRequest{
			Revision: stringInt(1), Reason: stringPtr("liquidation review"),
		})
	var missingErr *MissingProofError
	if !errors.Is(err, ErrDeregistrationProofMissing) || !errors.As(err, &missingErr) ||
		missingErr.Ground != GroundLiquidation ||
		!slices.Contains(missingErr.MissingProofs, ProofLiquidatorCertificate) {
		t.Fatalf("proof-required approve error = %v", err)
	}
	blockedHTTP := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(org.Taxpayer.TIN, statusReq.Reference, "approve"),
		actionBody(t, 1, "liquidation review"), "")
	assertStatus(t, blockedHTTP, http.StatusConflict)
	problem := decodeProblem(t, blockedHTTP)
	if len(problem.Errors) != 1 || problem.Errors[0].Reason != "missing_proof" {
		t.Fatalf("proof-required problem = %+v", problem)
	}
	if got := scalarString(t, s.store,
		`SELECT verification_state FROM taxpayer_status_request WHERE reference = $1`, statusReq.Reference); got != VerificationOutcomeBlockedMissingProof {
		t.Fatalf("persisted blocked state = %q", got)
	}
}

func r4aOutcomeCallerRejectedFlag(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	org := approveNewProfile(t, s, "organisation", validOrganisation())
	today := fixedInstant.Format("2006-01-02")
	propose := proposeWithVerification(t, s, org.Taxpayer.TIN, TaxpayerStatusDeregistered,
		"LIQPETITION-REJECTED", today, map[string]any{
			"ground":             GroundLiquidation,
			"source":             VerificationSourceRegister,
			"register_reference": "REG-REJECT-1",
			"register_confirmed": false,
			"event_date":         today,
		})
	assertStatus(t, propose, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, propose).Errors, "/register_confirmed"); !ok || issue.Reason != reasonNotAllowed {
		t.Fatalf("caller flag issue = %+v", decodeProblem(t, propose).Errors)
	}
}

func r4aOutcomeExplicitRejection(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000614", "Kira", "Kestrel", "100000.00", []any{})
	today := fixedInstant.Format("2006-01-02")
	propose := proposeWithVerification(t, s, app.Taxpayer.TIN, TaxpayerStatusDeregistered,
		"CLOSE-614", today, nil)
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	rejectedBody := mustJSON(t, map[string]any{
		"ground":   GroundClosure,
		"source":   VerificationSourceDocumentary,
		"rejected": true,
		"reason":   "closure proof disputed",
	})
	rejectedRec := s.request(t, tokenMakerA, http.MethodPost,
		deregistrationVerificationPath(app.Taxpayer.TIN, statusReq.Reference), rejectedBody, "")
	assertStatus(t, rejectedRec, http.StatusOK)
	rejected := decodeDeregistrationVerification(t, rejectedRec)
	if rejected.Outcome != VerificationOutcomeRejected || rejected.Reason != "closure proof disputed" {
		t.Fatalf("explicit rejection verification = %+v", rejected)
	}
}

func TestE4aSupportingValidation(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000615", "Lena", "Lake", "100000.00", []any{})
	tin := app.Taxpayer.TIN
	today := fixedInstant.Format("2006-01-02")

	propose := proposeWithVerification(t, s, tin, TaxpayerStatusDeregistered, "CLOSE-615", today, nil)
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	path := deregistrationVerificationPath(tin, statusReq.Reference)

	cases := []struct {
		name    string
		body    map[string]any
		status  int
		pointer string
	}{
		{
			name: "caller confirmation flag is rejected",
			body: map[string]any{
				"source": VerificationSourceRegister, "register_confirmed": true,
				"register_reference": "REG-1",
			},
			status: http.StatusUnprocessableEntity, pointer: "/register_confirmed",
		},
		{
			name:   "invalid ground",
			body:   map[string]any{"ground": "bankruptcy"},
			status: http.StatusUnprocessableEntity, pointer: "/ground",
		},
		{
			name:   "ground not allowed for closure",
			body:   map[string]any{"ground": GroundLiquidation},
			status: http.StatusUnprocessableEntity, pointer: "/ground",
		},
		{
			name:   "invalid source",
			body:   map[string]any{"source": "oral_testimony"},
			status: http.StatusUnprocessableEntity, pointer: "/source",
		},
		{
			name:   "invalid event date",
			body:   map[string]any{"event_date": "not-a-day"},
			status: http.StatusUnprocessableEntity, pointer: "/event_date",
		},
		{
			name:   "future event date",
			body:   map[string]any{"event_date": "2026-12-16"},
			status: http.StatusUnprocessableEntity, pointer: "/event_date",
		},
		{
			name:   "blank evidence item",
			body:   map[string]any{"evidence_items": []string{" "}},
			status: http.StatusUnprocessableEntity, pointer: "/evidence_items",
		},
		{
			name:   "too long evidence reference",
			body:   map[string]any{"evidence_references": []string{strings.Repeat("A", 161)}},
			status: http.StatusUnprocessableEntity, pointer: "/evidence_references",
		},
		{
			name:   "too long executor reference",
			body:   map[string]any{"executor_reference": strings.Repeat("E", 161)},
			status: http.StatusUnprocessableEntity, pointer: "/executor_reference",
		},
		{
			name:   "too long register reference",
			body:   map[string]any{"register_reference": strings.Repeat("R", 161)},
			status: http.StatusUnprocessableEntity, pointer: "/register_reference",
		},
		{
			name:   "too long reason",
			body:   map[string]any{"reason": strings.Repeat("r", 501)},
			status: http.StatusUnprocessableEntity, pointer: "/reason",
		},
		{
			name:   "invalid revision",
			body:   map[string]any{"revision": 0},
			status: http.StatusUnprocessableEntity, pointer: "/revision",
		},
		{
			name:   "stale revision",
			body:   map[string]any{"revision": 99},
			status: http.StatusConflict,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := s.request(t, tokenMakerA, http.MethodPost, path, mustJSON(t, tc.body), "")
			assertStatus(t, rec, tc.status)
			if tc.pointer != "" {
				if _, ok := findIssue(decodeProblem(t, rec).Errors, tc.pointer); !ok {
					t.Fatalf("validation errors = %+v, want pointer %s",
						decodeProblem(t, rec).Errors, tc.pointer)
				}
			}
		})
	}

	// Evidence items present without a reference are invalid, not confirmed.
	noRefBody := mustJSON(t, map[string]any{
		"ground":         GroundClosure,
		"source":         VerificationSourceDocumentary,
		"evidence_items": []string{ProofClosureEvidence},
	})
	noRef := s.request(t, tokenMakerA, http.MethodPost, path, noRefBody, "")
	assertStatus(t, noRef, http.StatusUnprocessableEntity)
	if _, ok := findIssue(decodeProblem(t, noRef).Errors, "/evidence_references"); !ok {
		t.Fatalf("no-reference errors = %+v", decodeProblem(t, noRef).Errors)
	}

	// Method, role, missing case and missing verification errors.
	assertStatus(t, s.request(t, tokenOwner, http.MethodDelete, path, "", ""), http.StatusMethodNotAllowed)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path,
		mustJSON(t, map[string]any{"source": VerificationSourceRegister, "register_confirmed": true,
			"register_reference": "REG-1"}), ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodPost, path,
		mustJSON(t, map[string]any{"source": VerificationSourceRegister, "register_confirmed": true,
			"register_reference": "REG-1"}), ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet,
		deregistrationVerificationPath(tin, "taxpayerstat-missing"), "", ""), http.StatusNotFound)

	// Non-terminal cases cannot capture deregistration grounds.
	other := approveBusiness(t, s, "000000617", "Nora", "Nook", "500000.00", []any{})
	activateTypes(t, s, other.Taxpayer.TIN, today, "vat")
	suspend := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(other.Taxpayer.TIN),
		proposeStatusBody(t, 1, TaxpayerStatusSuspended, "temporary", nil), "")
	assertStatus(t, suspend, http.StatusOK)
	suspendReq := decodeTaxpayerStatusRequest(t, suspend)
	suspendPath := deregistrationVerificationPath(other.Taxpayer.TIN, suspendReq.Reference)
	nonTerminal := s.request(t, tokenMakerA, http.MethodPost, suspendPath,
		mustJSON(t, map[string]any{"source": VerificationSourceRegister, "register_confirmed": true,
			"register_reference": "REG-1"}), "")
	assertStatus(t, nonTerminal, http.StatusConflict)

	// Service-level authorization edges.
	if _, err := s.svc.VerifyDeregistrationGrounds(t.Context(), auth.Principal{}, "req",
		tin, statusReq.Reference, DeregistrationVerificationRequest{}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous verify error = %v, want forbidden", err)
	}
	if _, err := s.svc.DeregistrationVerificationForCase(t.Context(), auth.Principal{}, "req",
		tin, statusReq.Reference); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous read error = %v, want forbidden", err)
	}
	if _, err := s.svc.ListDeregistrationVerifications(t.Context(), auth.Principal{}, "req", tin); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous list error = %v, want forbidden", err)
	}
	otherApplicant := auth.Principal{ID: domain.PrincipalID("principal-other"), Roles: []auth.Role{auth.RoleApplicant}}
	if _, err := s.svc.DeregistrationVerificationForCase(t.Context(), otherApplicant, "req",
		tin, statusReq.Reference); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("other applicant read error = %v, want forbidden", err)
	}
	if _, err := s.svc.ListDeregistrationVerifications(t.Context(), otherApplicant, "req", tin); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("other applicant list error = %v, want forbidden", err)
	}
}

func TestE4aSupportingRecapture(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000618", "Otto", "Orchard", "100000.00", []any{})
	today := fixedInstant.Format("2006-01-02")
	propose := proposeWithVerification(t, s, app.Taxpayer.TIN, TaxpayerStatusDeregistered,
		"CLOSE-618", today, documentaryClosureVerification("CLOSE-618", today))
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	if _, err := s.store.Exec(t.Context(),
		`DELETE FROM deregistration_ground_verification WHERE case_reference = $1`, statusReq.Reference); err != nil {
		t.Fatalf("delete retained verification: %v", err)
	}
	approved := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(app.Taxpayer.TIN, statusReq.Reference, "approve"),
		actionBody(t, 1, "closure verified"), "")
	assertStatus(t, approved, http.StatusOK)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM deregistration_ground_verification WHERE case_reference = $1 AND outcome = $2`,
		statusReq.Reference, VerificationOutcomeConfirmed); got != 1 {
		t.Fatalf("auto-captured verification rows = %d, want 1", got)
	}

	blockedServer := newTestServer(t)
	org := approveNewProfile(t, blockedServer, "organisation", validOrganisation())
	orgPropose := proposeWithVerification(t, blockedServer, org.Taxpayer.TIN,
		TaxpayerStatusDeregistered, "LIQPETITION-618", today, nil)
	assertStatus(t, orgPropose, http.StatusOK)
	orgReq := decodeTaxpayerStatusRequest(t, orgPropose)
	if _, err := blockedServer.store.Exec(t.Context(),
		`DELETE FROM deregistration_ground_verification WHERE case_reference = $1`, orgReq.Reference); err != nil {
		t.Fatalf("delete retained liquidation verification: %v", err)
	}
	blocked := blockedServer.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(org.Taxpayer.TIN, orgReq.Reference, "approve"),
		actionBody(t, 1, "liquidation review"), "")
	assertStatus(t, blocked, http.StatusConflict)
	if got := scalarString(t, blockedServer.store,
		`SELECT verification_state FROM taxpayer_status_request WHERE reference = $1`, orgReq.Reference); got != VerificationOutcomeBlockedMissingProof {
		t.Fatalf("auto-captured blocked state = %q", got)
	}
	if got := scalarInt(t, blockedServer.store,
		`SELECT count(*) FROM deregistration_ground_verification WHERE case_reference = $1`, orgReq.Reference); got != 0 {
		t.Fatalf("blocked approval persisted verification rows = %d, want 0", got)
	}
}

func TestE4aSupportingHelpers(t *testing.T) {
	t.Parallel()
	e4aAssertProofHelpers(t)
	e4aAssertVerificationErrorsAndHelpers(t)
	e4aAssertGroundVerificationStoreEdges(t)
}

func e4aAssertProofHelpers(t *testing.T) {
	t.Helper()
	if got := RequiredProofsForGround(GroundLiquidation); len(got) != 1 ||
		got[0].Code != ProofLiquidatorCertificate || !strings.Contains(got[0].Name, "liquidator") {
		t.Fatalf("liquidation checklist = %+v", got)
	}
	if got := RequiredProofsForGround("unknown"); len(got) != 0 {
		t.Fatalf("unknown checklist = %+v, want empty", got)
	}
	if got := proofDisplayName("unknown_code"); got != "unknown_code" {
		t.Fatalf("unknown proof display name = %q", got)
	}
	if got := proofDisplayName(ProofClosureEvidence); got != "closure evidence" {
		t.Fatalf("closure proof display name = %q", got)
	}
	if got := missingProofDetails(nil); got != nil {
		t.Fatalf("nil missing proof details = %+v", got)
	}
	missingErr := &MissingProofError{CaseReference: "case-1", Ground: GroundLiquidation,
		MissingProofs: []string{ProofLiquidatorCertificate}}
	if !strings.Contains(missingErr.Error(), ProofLiquidatorCertificate) ||
		!errors.Is(missingErr, ErrDeregistrationProofMissing) ||
		!errors.Is(missingErr, domain.ErrConflict) {
		t.Fatalf("missing proof error = %v", missingErr)
	}
	if got := (&MissingProofError{}).Error(); !strings.Contains(got, "mandatory proof is missing") {
		t.Fatalf("empty missing proof error = %q", got)
	}
}

func e4aAssertVerificationErrorsAndHelpers(t *testing.T) {
	t.Helper()
	pendingErr := &VerificationOutcomeError{CaseReference: "case-1", Outcome: VerificationOutcomePending}
	if !errors.Is(pendingErr, ErrDeregistrationVerificationPending) ||
		!errors.Is(pendingErr, domain.ErrConflict) {
		t.Fatalf("pending outcome error = %v", pendingErr)
	}
	rejectedErr := &VerificationOutcomeError{CaseReference: "case-1", Outcome: VerificationOutcomeRejected}
	if !errors.Is(rejectedErr, ErrDeregistrationVerificationRejected) {
		t.Fatalf("rejected outcome error = %v", rejectedErr)
	}
	if !(&TaxpayerStatusRequest{ProposedState: TaxpayerStatusSuspended}).GroundsCanProceed() {
		t.Fatal("non-terminal case should be allowed to proceed")
	}
	if (&TaxpayerStatusRequest{ProposedState: TaxpayerStatusDeregistered}).GroundsCanProceed() {
		t.Fatal("terminal case without confirmation must not proceed")
	}
	if got := pointerValue(nil); got != "" {
		t.Fatalf("nil pointer value = %q", got)
	}
	if got := boolPointer(true); got == nil || !*got {
		t.Fatal("boolPointer helper failed")
	}
	issues := issueList{}
	if got := resolveVerificationGround(GroundDeath, duplicate.KindOrganisation,
		TaxpayerStatusDeregistered, &issues); got != GroundDeath || len(issues) == 0 {
		t.Fatalf("invalid death ground result = %q issues=%+v", got, issues)
	}
	issues = issueList{}
	if got := resolveVerificationSource("", DeregistrationVerificationRequest{
		RegisterReference: stringPtr("REG-1"),
	}, &issues); got != VerificationSourceRegister || len(issues) != 0 {
		t.Fatalf("source inference result = %q issues=%+v", got, issues)
	}
}

func e4aAssertGroundVerificationStoreEdges(t *testing.T) {
	t.Helper()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000616", "Mona", "Marsh", "100000.00", []any{})
	today := fixedInstant.Format("2006-01-02")
	propose := proposeWithVerification(t, s, app.Taxpayer.TIN, TaxpayerStatusDeregistered,
		"CLOSE-616", today, documentaryClosureVerification("CLOSE-616", today))
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	existing, found, err := loadGroundVerificationByCase(t.Context(), s.store, statusReq.Reference)
	if err != nil || !found || existing.Outcome != VerificationOutcomeConfirmed {
		t.Fatalf("load existing verification = %+v found=%v err=%v", existing, found, err)
	}
	if _, found, err := loadGroundVerificationByCase(t.Context(), s.store, "missing-case"); err != nil || found {
		t.Fatalf("missing verification = found %v err %v", found, err)
	}
	e4aAssertGroundVerificationMissingWrites(t, s, statusReq)
	e4aAssertGroundVerificationExistingWrites(t, s, statusReq, existing)
	e4aAssertGroundVerificationCanceledWrites(t, s, statusReq, app.TaxpayerRef, existing)
	e4aAssertGroundVerificationMissingTable(t, s, statusReq, app.TaxpayerRef)
}

func e4aAssertGroundVerificationMissingWrites(t *testing.T, s *testServer, statusReq TaxpayerStatusRequest) {
	t.Helper()
	if err := updateTaxpayerStatusRequestVerification(t.Context(), s.store, "missing-case",
		VerificationOutcomeConfirmed, nil, fixedInstant); err == nil {
		t.Fatal("missing status request verification update unexpectedly succeeded")
	}
	if err := updateGroundVerification(t.Context(), s.store,
		DeregistrationGroundVerification{Reference: "missing-verification"}); err == nil {
		t.Fatal("missing verification update unexpectedly succeeded")
	}
	if err := insertGroundVerification(t.Context(), s.store, DeregistrationGroundVerification{
		Reference: "bad-date", CaseReference: statusReq.Reference, EventDate: "not-a-day",
	}); err == nil {
		t.Fatal("invalid event date verification insert unexpectedly succeeded")
	}
}

func e4aAssertGroundVerificationExistingWrites(t *testing.T, s *testServer, statusReq TaxpayerStatusRequest, existing DeregistrationGroundVerification) {
	t.Helper()
	if err := updateGroundVerification(t.Context(), s.store, DeregistrationGroundVerification{
		Reference: existing.Reference, EventDate: "not-a-day",
	}); err == nil {
		t.Fatal("invalid event date verification update unexpectedly succeeded")
	}
	if err := updateTaxpayerStatusRequestVerification(t.Context(), s.store,
		statusReq.Reference, VerificationOutcomeConfirmed, nil, fixedInstant); err != nil {
		t.Fatalf("update status request verification: %v", err)
	}
	badEvent := existing
	badEvent.EventDate = "not-a-day"
	if _, err := saveGroundVerification(t.Context(), s.store, badEvent, &badEvent, fixedInstant); err == nil {
		t.Fatal("save invalid verification unexpectedly succeeded")
	}
	if _, err := saveGroundVerification(t.Context(), s.store, existing, &existing, fixedInstant); err != nil {
		t.Fatalf("save existing verification: %v", err)
	}
	if _, err := saveGroundVerification(t.Context(), s.store, existing, nil, fixedInstant); err == nil {
		t.Fatal("duplicate verification insert unexpectedly succeeded")
	}
}

func e4aAssertGroundVerificationCanceledWrites(t *testing.T, s *testServer, statusReq TaxpayerStatusRequest, taxpayerRef string, existing DeregistrationGroundVerification) {
	t.Helper()
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := loadGroundVerificationByCase(canceled, s.store, statusReq.Reference); err == nil {
		t.Fatal("canceled load verification unexpectedly succeeded")
	}
	if _, err := listGroundVerificationsByTaxpayer(canceled, s.store, taxpayerRef); err == nil {
		t.Fatal("canceled list verification unexpectedly succeeded")
	}
	if err := insertGroundVerification(canceled, s.store, existing); err == nil {
		t.Fatal("canceled insert verification unexpectedly succeeded")
	}
	if err := updateGroundVerification(canceled, s.store, existing); err == nil {
		t.Fatal("canceled update verification unexpectedly succeeded")
	}
	if err := updateTaxpayerStatusRequestVerification(canceled, s.store,
		statusReq.Reference, VerificationOutcomeConfirmed, nil, fixedInstant); err == nil {
		t.Fatal("canceled status request verification update unexpectedly succeeded")
	}
	if _, err := saveGroundVerification(canceled, s.store, existing, &existing, fixedInstant); err == nil {
		t.Fatal("canceled save verification unexpectedly succeeded")
	}
}

func e4aAssertGroundVerificationMissingTable(t *testing.T, s *testServer, statusReq TaxpayerStatusRequest, taxpayerRef string) {
	t.Helper()
	renameTable(t, s, "deregistration_ground_verification", "deregistration_ground_verification_moved")
	if _, _, err := loadGroundVerificationByCase(t.Context(), s.store, statusReq.Reference); err == nil {
		t.Fatal("load verification from missing table unexpectedly succeeded")
	}
	if _, err := listGroundVerificationsByTaxpayer(t.Context(), s.store, taxpayerRef); err == nil {
		t.Fatal("list verification from missing table unexpectedly succeeded")
	}
	renameTable(t, s, "deregistration_ground_verification_moved", "deregistration_ground_verification")
}
