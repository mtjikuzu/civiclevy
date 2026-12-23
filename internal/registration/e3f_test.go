package registration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func requireSuspensionCaseReference(t *testing.T, reg TypeRegistration) string {
	t.Helper()
	if reg.Suspension == nil || reg.Suspension.CaseReference == "" {
		t.Fatalf("registration response missing suspension clearance case: %+v", reg)
	}
	return reg.Suspension.CaseReference
}

// recordAllSuspensionGatesPassed has Accounting confirm a zero balance for the
// case's registration today, then records every gate as passed.
func recordAllSuspensionGatesPassed(t *testing.T, s *testServer, caseRef string) {
	t.Helper()
	seedZeroBalances(t, s, scalarString(t, s.store, `SELECT registration FROM suspension_case WHERE reference = $1`, caseRef))
	for _, kind := range []string{
		SuspensionCheckOpenCases, SuspensionCheckUnpostedReturns, SuspensionCheckBalances,
	} {
		if _, err := s.svc.RecordSuspensionGate(t.Context(), e3bFinalChecker,
			"req-e3f-gate-"+kind, caseRef, kind,
			SuspensionGateDecisionRequest{Outcome: e3bStringPtr(SuspensionCheckPassed)}); err != nil {
			t.Fatalf("record gate %s: %v", kind, err)
		}
	}
}

func completeSuspensionClearance(t *testing.T, s *testServer, caseRef string) SuspensionCase {
	t.Helper()
	recordAllSuspensionGatesPassed(t, s, caseRef)
	executed, err := s.svc.ApproveSuspensionCase(t.Context(), e3bFinalChecker,
		"req-e3f-final-"+caseRef, caseRef, SuspensionCaseDecisionRequest{
			Reason: e3bStringPtr("clearance gates passed"),
		})
	if err != nil {
		t.Fatalf("final suspension decision: %v", err)
	}
	return executed
}

func loadTypeRegistrationByRef(t *testing.T, s *testServer, tin, reference string) TypeRegistration {
	t.Helper()
	rec := s.request(t, tokenOwner, http.MethodGet,
		"/api/v1/taxpayers/"+tin+"/tax-types", "", "")
	assertStatus(t, rec, http.StatusOK)
	for _, reg := range decodeTypeRegistrations(t, rec) {
		if reg.Reference == reference {
			return reg
		}
	}
	t.Fatalf("registration %s missing from taxpayer list", reference)
	return TypeRegistration{}
}

func e3fProposeSuspension(t *testing.T, s *testServer, token, tin, reference string) TypeStatusRequest {
	t.Helper()
	today := fixedInstant.Format("2006-01-02")
	rec := s.request(t, token, http.MethodPost, typeStatusRequestsPath(tin, reference),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "clearance required suspension",
			map[string]any{"event_date": today}), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeTypeStatusRequest(t, rec)
}

func e3fDecisionPaths(tin, reference, request string) (string, string, string) {
	return typeStatusDecisionPath(tin, reference, request, "approve"),
		"/api/v1/type-registrations/" + reference + "/status-requests/" + request + "/approve",
		"/api/v1/type-status-requests/" + request + "/approve"
}

func e3fApproveStatus(t *testing.T, s *testServer, path string) TypeRegistration {
	t.Helper()
	rec := s.request(t, tokenCheckerA, http.MethodPost, path, actionBody(t, 1, "supervisor approval"), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeTypeRegistration(t, rec)
}

func e3fReasonBody(t *testing.T, reason string) string {
	t.Helper()
	return mustJSON(t, map[string]any{"reason": reason})
}

func e3fOpenPendingCase(t *testing.T, number, given, family string) (*e3bFixture, TypeRegistration, string) {
	t.Helper()
	open := NewLocalOpenCasesAdapter()
	filing := NewLocalSuspensionFilingAdapter()
	s2 := newTestServerWith(t,
		WithOpenCasesPort(open), WithSuspensionFilingPort(filing))
	app := approveBusiness(t, s2, number, given, family, "500000.00", []any{})
	today := fixedInstant.Format("2006-01-02")
	active := activateTypes(t, s2, app.Taxpayer.TIN, today, "vat")
	vat := active["vat"]
	seedZeroBalances(t, s2, vat.Reference)
	req := e3fProposeSuspension(t, s2, tokenMakerA, app.Taxpayer.TIN, vat.Reference)
	first, _, _ := e3fDecisionPaths(app.Taxpayer.TIN, vat.Reference, req.Reference)
	reg := e3fApproveStatus(t, s2, first)
	caseRef := requireSuspensionCaseReference(t, reg)
	return &e3bFixture{s: s2, app: app, active: active, vat: vat, open: open, filing: filing},
		vat, caseRef
}

func e3fCaseState(t *testing.T, s *testServer, caseRef string) string {
	t.Helper()
	return scalarString(t, s.store, `SELECT state FROM suspension_case WHERE reference = $1`, caseRef)
}

func e3fCaseRevision(t *testing.T, s *testServer, caseRef string) int64 {
	t.Helper()
	return scalarInt(t, s.store, `SELECT revision FROM suspension_case WHERE reference = $1`, caseRef)
}

func e3fSuspendedHistoryCount(t *testing.T, s *testServer, reference string) int64 {
	t.Helper()
	return scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		reference, ActionTypeRegistrationSuspended)
}

func TestE3fMissingPrerequisiteFirstStatusRouteWaits(t *testing.T) {
	t.Parallel()
	e3fAssertMissingPrerequisiteWaiting(t, "000000901", "Nora", "Nine", true)
}

func TestE3fMissingPrerequisiteAliasStatusRouteWaits(t *testing.T) {
	t.Parallel()
	e3fAssertMissingPrerequisiteWaiting(t, "000000902", "Owen", "One", false)
}

func e3fAssertMissingPrerequisiteWaiting(t *testing.T, number, given, family string, firstRoute bool) {
	t.Helper()
	sim := NewLocalFilingSimulation()
	s := newTestServerWith(t, WithFilingSimulation(sim))
	app, vat := e3aActiveVAT(t, s, number, given, family)
	today := fixedInstant.Format("2006-01-02")
	prerequisite := e3aReturn("vat-2026-10", "2026-10-01", "2026-10-31", today)
	sim.SeedReturn(app.TaxpayerRef, "vat", prerequisite)

	statusReq := e3fProposeSuspension(t, s, tokenOwner, app.Taxpayer.TIN, vat.Reference)
	if len(statusReq.OutstandingReturns) != 1 || statusReq.OutstandingReturns[0].Obligation != "vat-2026-10" {
		t.Fatalf("captured prerequisites = %+v, want vat-2026-10", statusReq.OutstandingReturns)
	}
	first, _, alias := e3fDecisionPaths(app.Taxpayer.TIN, vat.Reference, statusReq.Reference)
	route := alias
	if firstRoute {
		route = first
	}
	reg := e3fApproveStatus(t, s, route)
	if reg.State != TypeRegistrationStateActive {
		t.Fatalf("registration state after unfiled prerequisite approval = %q, want active", reg.State)
	}
	if reg.Suspension == nil || reg.Suspension.Status != SuspensionClearanceStatusWaiting {
		t.Fatalf("clearance view = %+v, want waiting", reg.Suspension)
	}
	if len(reg.Suspension.OutstandingPrerequisites) != 1 ||
		reg.Suspension.OutstandingPrerequisites[0].Obligation != "vat-2026-10" ||
		len(reg.Suspension.GatesOutstanding) != 3 || reg.Suspension.SuspensionPermitted {
		t.Fatalf("waiting clearance view = %+v", reg.Suspension)
	}
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("stored state = %q, want active", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM suspension_case`); got != 0 {
		t.Fatalf("suspension cases after unfiled prerequisite = %d, want 0", got)
	}
	if got := scalarString(t, s.store,
		`SELECT decision_state FROM type_registration_status_request WHERE reference = $1`,
		statusReq.Reference); got != TypeStatusRequestPending {
		t.Fatalf("status request state = %q, want pending and retryable", got)
	}

	sim.MarkFiled(app.TaxpayerRef, "vat", "vat-2026-10")
	retried := e3fApproveStatus(t, s, route)
	if retried.State != TypeRegistrationStateActive || retried.Suspension == nil ||
		retried.Suspension.Status != SuspensionClearanceStatusPendingCase ||
		retried.Suspension.CaseReference == "" {
		t.Fatalf("retried approval = %+v, want pending clearance case", retried)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM suspension_case`); got != 1 {
		t.Fatalf("suspension cases after prerequisite filed = %d, want 1", got)
	}
	if got := e3fSuspendedHistoryCount(t, s, vat.Reference); got != 0 {
		t.Fatalf("suspension history rows = %d, want 0 before clearance", got)
	}
}

func TestE3fAllPrerequisitesFiledInitiatesOnePendingCaseAndLocks(t *testing.T) {
	t.Parallel()
	sim := NewLocalFilingSimulation()
	s := newTestServerWith(t, WithFilingSimulation(sim))
	app, vat := e3aActiveVAT(t, s, "000000903", "Pia", "Pine")
	today := fixedInstant.Format("2006-01-02")
	sim.SeedReturn(app.TaxpayerRef, "vat", e3aReturn("vat-2026-10", "2026-10-01", "2026-10-31", today))
	statusReq := e3fProposeSuspension(t, s, tokenOwner, app.Taxpayer.TIN, vat.Reference)
	sim.MarkFiled(app.TaxpayerRef, "vat", "vat-2026-10")
	first, _, alias := e3fDecisionPaths(app.Taxpayer.TIN, vat.Reference, statusReq.Reference)
	opened := e3fApproveStatus(t, s, first)
	caseRef := requireSuspensionCaseReference(t, opened)
	if opened.State != TypeRegistrationStateActive || opened.Suspension.Status != SuspensionClearanceStatusPendingCase ||
		opened.Suspension.CaseState != SuspensionCaseStateOpened {
		t.Fatalf("opened clearance view = %+v, want active pending case", opened.Suspension)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM suspension_case WHERE registration = $1 AND state = 'opened' AND supervisor = 'principal-checker-a'`,
		vat.Reference); got != 1 {
		t.Fatalf("pending cases for request = %d, want 1 opened by supervisor", got)
	}
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("account state after initiation = %q, want active", got)
	}
	for _, operation := range []TaxTypeOperation{TaxTypeOperationMaintenance, TaxTypeOperationTransfer} {
		err := s.svc.AuthorizeTaxTypeOperation(t.Context(), vat.Reference, operation)
		var locked *SuspensionLockedError
		if !errors.As(err, &locked) {
			t.Fatalf("%s while case pending = %v, want SuspensionLockedError", operation, err)
		}
	}
	for _, operation := range []TaxTypeOperation{TaxTypeOperationCorrection, TaxTypeOperationPayment} {
		if err := s.svc.AuthorizeTaxTypeOperation(t.Context(), vat.Reference, operation); err != nil {
			t.Fatalf("%s while case pending = %v, want nil", operation, err)
		}
	}

	replay := e3fApproveStatus(t, s, alias)
	if replay.Suspension == nil || replay.Suspension.CaseReference != caseRef {
		t.Fatalf("alias replay case = %+v, want %s", replay.Suspension, caseRef)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM suspension_case`); got != 1 {
		t.Fatalf("cases after alias replay = %d, want 1", got)
	}
	_, err := s.svc.OpenSuspensionCase(t.Context(), e3bSupervisor, "req-e3f-direct-open",
		app.Taxpayer.TIN, vat.Reference, SuspensionCaseRequest{Reason: e3bStringPtr("duplicate")})
	var locked *SuspensionLockedError
	if !errors.As(err, &locked) {
		t.Fatalf("direct second case open = %v, want SuspensionLockedError", err)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM suspension_case`); got != 1 {
		t.Fatalf("cases after direct second open = %d, want 1", got)
	}
}

func TestE3fThreeIndependentGatesRequiredBeforeFinalDecision(t *testing.T) {
	t.Parallel()
	fx, vat, caseRef := e3fOpenPendingCase(t, "000000904", "Quin", "Quest")
	s := fx.s
	finalPath := "/api/v1/suspension-cases/" + caseRef + "/approve"
	gateBodies := map[string]string{
		SuspensionCheckOpenCases:       `{"outcome":"passed"}`,
		SuspensionCheckUnpostedReturns: `{"outcome":"passed"}`,
		SuspensionCheckBalances:        `{"outcome":"passed"}`,
	}
	openCasesPath := "/api/v1/suspension-cases/" + caseRef + "/checks/open_cases"
	firstGate := s.request(t, tokenCheckerFields, http.MethodPost, openCasesPath, gateBodies[SuspensionCheckOpenCases], "")
	assertStatus(t, firstGate, http.StatusOK)
	firstRevision := e3fCaseRevision(t, s, caseRef)
	repeatGate := s.request(t, tokenCheckerFields, http.MethodPost, openCasesPath, gateBodies[SuspensionCheckOpenCases], "")
	assertStatus(t, repeatGate, http.StatusOK)
	if got := e3fCaseRevision(t, s, caseRef); got != firstRevision {
		t.Fatalf("repeated gate changed case revision from %d to %d", firstRevision, got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM suspension_check WHERE case_ref = $1`, caseRef); got != 1 {
		t.Fatalf("checks after one gate = %d, want 1", got)
	}
	if got := scalarString(t, s.store,
		`SELECT string_agg(check_kind, ',' ORDER BY check_kind) FROM suspension_check WHERE case_ref = $1`, caseRef); got != SuspensionCheckOpenCases {
		t.Fatalf("recorded check kinds = %q, want only open_cases", got)
	}
	blocked := s.request(t, tokenCheckerFields, http.MethodPost, finalPath, e3fReasonBody(t, "premature"), "")
	assertStatus(t, blocked, http.StatusConflict)
	if got := e3bRegistrationState(t, fx, vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("account after rejected early decision = %q, want active", got)
	}

	assertStatus(t, s.request(t, tokenCheckerFields, http.MethodPost,
		"/api/v1/suspension-cases/"+caseRef+"/checks/unposted_returns",
		gateBodies[SuspensionCheckUnpostedReturns], ""), http.StatusOK)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM suspension_check WHERE case_ref = $1`, caseRef); got != 2 {
		t.Fatalf("checks after two gates = %d, want 2", got)
	}
	blocked = s.request(t, tokenCheckerFields, http.MethodPost, finalPath, e3fReasonBody(t, "still missing"), "")
	assertStatus(t, blocked, http.StatusConflict)
	if got := e3bRegistrationState(t, fx, vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("account after two-gate decision = %q, want active", got)
	}

	assertStatus(t, s.request(t, tokenCheckerFields, http.MethodPost,
		"/api/v1/suspension-cases/"+caseRef+"/checks/balances",
		gateBodies[SuspensionCheckBalances], ""), http.StatusOK)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM suspension_check WHERE case_ref = $1`, caseRef); got != 3 {
		t.Fatalf("checks after three gates = %d, want 3", got)
	}
	if got := e3fCaseState(t, s, caseRef); got != SuspensionCaseStateCleared {
		t.Fatalf("case state after three gates = %q, want cleared", got)
	}
	if got := e3bRegistrationState(t, fx, vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("account after three gates before final = %q, want active", got)
	}
	checkRec := s.request(t, tokenCheckerFields, http.MethodGet,
		"/api/v1/suspension-cases/"+caseRef, "", "")
	assertStatus(t, checkRec, http.StatusOK)
	check := decodeSuspensionCaseCheck(t, checkRec)
	if !check.SuspensionPermitted || len(check.GatesPassed) != 3 || len(check.GatesOutstanding) != 0 {
		t.Fatalf("check before final = %+v, want permitted with all gates passed", check)
	}
	final := s.request(t, tokenCheckerFields, http.MethodPost, finalPath, e3fReasonBody(t, "all gates clear"), "")
	assertStatus(t, final, http.StatusOK)
	if got := e3bRegistrationState(t, fx, vat.Reference); got != TypeRegistrationStateSuspended {
		t.Fatalf("account after final decision = %q, want suspended", got)
	}
}

func TestE3fFinalDecisionRejectsMissingOrFailedGate(t *testing.T) {
	t.Parallel()
	t.Run("missing gate", runE3fFinalDecisionMissingGate)
	t.Run("failed gate", runE3fFinalDecisionFailedGate)
}

func runE3fFinalDecisionMissingGate(t *testing.T) {
	t.Parallel()
	fx, vat, caseRef := e3fOpenPendingCase(t, "000000905", "Rami", "River")
	s := fx.s
	for _, kind := range []string{SuspensionCheckOpenCases, SuspensionCheckUnpostedReturns} {
		if _, err := s.svc.RecordSuspensionGate(t.Context(), e3bFinalChecker, "req-e3f-missing",
			caseRef, kind, SuspensionGateDecisionRequest{Outcome: e3bStringPtr(SuspensionCheckPassed)}); err != nil {
			t.Fatalf("record gate %s: %v", kind, err)
		}
	}
	rec := s.request(t, tokenCheckerFields, http.MethodPost,
		"/api/v1/suspension-cases/"+caseRef+"/approve", e3fReasonBody(t, "missing balances"), "")
	assertStatus(t, rec, http.StatusConflict)
	if got := e3bRegistrationState(t, fx, vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("account with missing gate = %q, want active", got)
	}
	if e3fCaseState(t, s, caseRef) == SuspensionCaseStateExecuted {
		t.Fatalf("case executed despite missing gate")
	}
}

func runE3fFinalDecisionFailedGate(t *testing.T) {
	t.Parallel()
	fx, vat, caseRef := e3fOpenPendingCase(t, "000000906", "Sami", "Stone")
	s := fx.s
	for _, gate := range []struct{ kind, outcome string }{
		{SuspensionCheckOpenCases, SuspensionCheckPassed},
		{SuspensionCheckUnpostedReturns, SuspensionCheckPassed},
		{SuspensionCheckBalances, SuspensionCheckFailed},
	} {
		if _, err := s.svc.RecordSuspensionGate(t.Context(), e3bFinalChecker, "req-e3f-failed",
			caseRef, gate.kind, SuspensionGateDecisionRequest{Outcome: e3bStringPtr(gate.outcome)}); err != nil {
			t.Fatalf("record gate %s: %v", gate.kind, err)
		}
	}
	rec := s.request(t, tokenCheckerFields, http.MethodPost,
		"/api/v1/suspension-cases/"+caseRef+"/approve", e3fReasonBody(t, "failed gate"), "")
	assertStatus(t, rec, http.StatusConflict)
	if got := e3bRegistrationState(t, fx, vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("account with failed gate = %q, want active", got)
	}
	if got := e3fCaseState(t, s, caseRef); got != SuspensionCaseStateBlocked {
		t.Fatalf("case state with failed gate = %q, want blocked", got)
	}
	if got := e3fSuspendedHistoryCount(t, s, vat.Reference); got != 0 {
		t.Fatalf("suspension history rows after failed gate = %d, want 0", got)
	}
}

func TestE3fDifferentAuthorisedCheckerRequiredForFinalDecision(t *testing.T) {
	t.Parallel()
	fx, vat, caseRef := e3fOpenPendingCase(t, "000000907", "Tara", "Tango")
	s := fx.s
	recordAllSuspensionGatesPassed(t, s, caseRef)
	clearRevision := e3fCaseRevision(t, s, caseRef)
	finalPath := "/api/v1/suspension-cases/" + caseRef + "/approve"
	attempts := []struct {
		name       string
		token      string
		wantStatus []int
	}{
		{name: "initiator same actor", token: tokenCheckerA, wantStatus: []int{http.StatusForbidden}},
		{name: "unprivileged maker", token: tokenMakerA, wantStatus: []int{http.StatusForbidden}},
		{name: "out of scope checker", token: tokenCheckerB, wantStatus: []int{http.StatusForbidden, http.StatusNotFound}},
	}
	for _, attempt := range attempts {
		rec := s.request(t, attempt.token, http.MethodPost, finalPath, e3fReasonBody(t, "attempt"), "")
		if !e3fStatusIn(rec.Code, attempt.wantStatus) {
			t.Fatalf("%s status = %d (%s), want one of %v", attempt.name, rec.Code, rec.Body.String(), attempt.wantStatus)
		}
		if got := e3bRegistrationState(t, fx, vat.Reference); got != TypeRegistrationStateActive {
			t.Fatalf("%s changed account state to %q", attempt.name, got)
		}
		if got := e3fCaseState(t, s, caseRef); got != SuspensionCaseStateCleared {
			t.Fatalf("%s changed case state to %q", attempt.name, got)
		}
		if got := e3fCaseRevision(t, s, caseRef); got != clearRevision {
			t.Fatalf("%s changed case revision from %d to %d", attempt.name, clearRevision, got)
		}
		if got := e3fSuspendedHistoryCount(t, s, vat.Reference); got != 0 {
			t.Fatalf("%s recorded suspension history = %d", attempt.name, got)
		}
	}
	final := s.request(t, tokenCheckerFields, http.MethodPost, finalPath, e3fReasonBody(t, "independent clearance"), "")
	assertStatus(t, final, http.StatusOK)
	caseBody := decodeSuspensionCaseForTest(t, final)
	if caseBody.State != SuspensionCaseStateExecuted || caseBody.FinalChecker != "principal-checker-fields" {
		t.Fatalf("executed case = %+v", caseBody)
	}
	if got := e3bRegistrationState(t, fx, vat.Reference); got != TypeRegistrationStateSuspended {
		t.Fatalf("account after independent final = %q, want suspended", got)
	}
}

func e3fStatusIn(status int, wanted []int) bool {
	for _, candidate := range wanted {
		if status == candidate {
			return true
		}
	}
	return false
}

func decodeSuspensionCaseCheck(t *testing.T, rec *httptest.ResponseRecorder) SuspensionCaseCheck {
	t.Helper()
	var check SuspensionCaseCheck
	if err := decodeJSONForTest(rec, &check); err != nil {
		t.Fatalf("decode suspension case check: %v body=%s", err, rec.Body.String())
	}
	return check
}

func decodeSuspensionCaseForTest(t *testing.T, rec *httptest.ResponseRecorder) SuspensionCase {
	t.Helper()
	var c SuspensionCase
	if err := decodeJSONForTest(rec, &c); err != nil {
		t.Fatalf("decode suspension case: %v body=%s", err, rec.Body.String())
	}
	return c
}

func TestE3fScopedCaseCheckFiltersByScope(t *testing.T) {
	t.Parallel()
	t.Run("all gates passed", func(t *testing.T) {
		t.Parallel()
		fx, _, caseRef := e3fOpenPendingCase(t, "000000908", "Uma", "Union")
		s := fx.s
		recordAllSuspensionGatesPassed(t, s, caseRef)
		path := "/api/v1/suspension-cases/" + caseRef
		inScope := s.request(t, tokenCheckerFields, http.MethodGet, path, "", "")
		assertStatus(t, inScope, http.StatusOK)
		check := decodeSuspensionCaseCheck(t, inScope)
		if check.Reference != caseRef || check.State != SuspensionCaseStateCleared ||
			len(check.Gates) != 3 || len(check.GatesPassed) != 3 || len(check.GatesOutstanding) != 0 ||
			!check.SuspensionPermitted {
			t.Fatalf("in-scope check = %+v, want all gates passed and permitted", check)
		}
		initiator := s.request(t, tokenCheckerA, http.MethodGet, path, "", "")
		assertStatus(t, initiator, http.StatusOK)
		if check := decodeSuspensionCaseCheck(t, initiator); check.SuspensionPermitted {
			t.Fatalf("initiator check permitted = true, want false: %+v", check)
		}
		outOfScope := s.request(t, tokenCheckerB, http.MethodGet, path, "", "")
		assertStatus(t, outOfScope, http.StatusNotFound)
		if strings.Contains(outOfScope.Body.String(), caseRef) {
			t.Fatalf("out-of-scope response leaked case: %s", outOfScope.Body.String())
		}
		unauthorised := s.request(t, tokenOwner, http.MethodGet, path, "", "")
		assertStatus(t, unauthorised, http.StatusForbidden)
		if strings.Contains(unauthorised.Body.String(), caseRef) {
			t.Fatalf("unauthorised response leaked case: %s", unauthorised.Body.String())
		}
	})
	t.Run("outstanding gates", func(t *testing.T) {
		t.Parallel()
		fx, _, caseRef := e3fOpenPendingCase(t, "000000909", "Vera", "Vale")
		s := fx.s
		if _, err := s.svc.RecordSuspensionGate(t.Context(), e3bFinalChecker, "req-e3f-outstanding",
			caseRef, SuspensionCheckOpenCases,
			SuspensionGateDecisionRequest{Outcome: e3bStringPtr(SuspensionCheckPassed)}); err != nil {
			t.Fatalf("record gate: %v", err)
		}
		rec := s.request(t, tokenCheckerFields, http.MethodGet, "/api/v1/suspension-cases/"+caseRef, "", "")
		assertStatus(t, rec, http.StatusOK)
		check := decodeSuspensionCaseCheck(t, rec)
		if check.State != SuspensionCaseStateChecksRecorded || len(check.GatesPassed) != 1 ||
			check.GatesPassed[0] != SuspensionCheckOpenCases || len(check.GatesOutstanding) != 2 ||
			check.SuspensionPermitted {
			t.Fatalf("outstanding check = %+v", check)
		}
	})
}

func TestE3fDirectSuspensionShortcutsAreBlocked(t *testing.T) {
	t.Parallel()
	// Use a fresh active type with a pending status request and no case yet so
	// every rejected shortcut must leave that state unchanged.
	s2 := newTestServerWith(t)
	app2, vat2 := e3aActiveVAT(t, s2, "000000911", "Xena", "Xray")
	req := e3fProposeSuspension(t, s2, tokenMakerA, app2.Taxpayer.TIN, vat2.Reference)
	first, typeRegAlias, topAlias := e3fDecisionPaths(app2.Taxpayer.TIN, vat2.Reference, req.Reference)
	body := actionBody(t, 1, "attempt")
	cases := []e3fShortcut{
		{"first route GET", http.MethodGet, first, ""},
		{"first route PUT", http.MethodPut, first, body},
		{"first route PATCH", http.MethodPatch, first, body},
		{"first route DELETE", http.MethodDelete, first, ""},
		{"first route HEAD", http.MethodHead, first, ""},
		{"first route trailing slash", http.MethodPost, first + "/", body},
		{"first route query flag", http.MethodPost, first + "?force=true&skip_clearance=1", body},
		{"type-reg alias GET", http.MethodGet, typeRegAlias, ""},
		{"type-reg alias trailing slash", http.MethodPost, typeRegAlias + "/", body},
		{"type-reg alias query flag", http.MethodPost, typeRegAlias + "?override=suspend", body},
		{"top alias GET", http.MethodGet, topAlias, ""},
		{"top alias trailing slash", http.MethodPost, topAlias + "/", body},
		{"top alias query flag", http.MethodPost, topAlias + "?direct=1", body},
		{"singular spelling", http.MethodPost,
			"/api/v1/type-status-request/" + req.Reference + "/approve", body},
		{"legacy suspend path", http.MethodPost,
			"/api/v1/taxpayers/" + app2.Taxpayer.TIN + "/tax-types/" + vat2.Reference + "/suspend", body},
		{"admin override path", http.MethodPost,
			"/api/v1/admin/tax-types/" + vat2.Reference + "/suspend", body},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e3fAssertShortcutBlocked(t, s2, vat2.Reference, req.Reference, tc)
		})
	}
}

type e3fShortcut struct {
	name, method, path, body string
}

func e3fAssertShortcutBlocked(t *testing.T, s *testServer, vatRef, requestRef string, tc e3fShortcut) {
	t.Helper()
	rec := s.request(t, tokenCheckerA, tc.method, tc.path, tc.body, "")
	if rec.Code < 400 || rec.Code >= 500 {
		t.Fatalf("%s status = %d (%s), want 4xx rejection", tc.name, rec.Code, rec.Body.String())
	}
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, vatRef); got != TypeRegistrationStateActive {
		t.Fatalf("%s changed account state to %q", tc.name, got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM suspension_case`); got != 0 {
		t.Fatalf("%s created %d suspension cases", tc.name, got)
	}
	if got := scalarString(t, s.store,
		`SELECT decision_state FROM type_registration_status_request WHERE reference = $1`,
		requestRef); got != TypeStatusRequestPending {
		t.Fatalf("%s altered status request state to %q", tc.name, got)
	}
	if got := e3fSuspendedHistoryCount(t, s, vatRef); got != 0 {
		t.Fatalf("%s recorded %d suspension history rows", tc.name, got)
	}
}

func TestE3fDirectServiceAndRepositorySuspensionGuards(t *testing.T) {
	t.Parallel()
	open := NewLocalOpenCasesAdapter()
	filing := NewLocalSuspensionFilingAdapter()
	s := newTestServerWith(t, WithOpenCasesPort(open), WithSuspensionFilingPort(filing))
	app := approveBusiness(t, s, "000000912", "Yara", "Yankee", "500000.00", []any{})
	today := fixedInstant.Format("2006-01-02")
	vat := activateTypes(t, s, app.Taxpayer.TIN, today, "vat")["vat"]
	ctx := t.Context()
	if _, err := transitionTypeRegistrationState(ctx, s.store, vat.Reference, vat.Revision,
		TypeRegistrationStateActive, TypeRegistrationStateSuspended, fixedInstant); !errors.Is(err, ErrSuspensionClearanceRequired) {
		t.Fatalf("repository transition to suspended error = %v, want ErrSuspensionClearanceRequired", err)
	}
	if _, err := transitionTypeRegistrationToSuspended(ctx, s.store, vat.Reference, vat.Revision,
		TypeRegistrationStateActive, fixedInstant); !errors.Is(err, ErrSuspensionClearanceRequired) {
		t.Fatalf("repository clearance transition without case error = %v, want ErrSuspensionClearanceRequired", err)
	}
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("account after direct repository shortcuts = %q, want active", got)
	}

	c, err := s.svc.OpenSuspensionCase(ctx, e3bSupervisor, "req-e3f-guard-open",
		app.Taxpayer.TIN, vat.Reference, SuspensionCaseRequest{Reason: e3bStringPtr("guard")})
	if err != nil {
		t.Fatalf("open case: %v", err)
	}
	_, err = s.svc.ApproveSuspensionCase(ctx, e3bFinalChecker, "req-e3f-guard-final",
		c.Reference, SuspensionCaseDecisionRequest{})
	var blocked *SuspensionBlockedError
	if !errors.As(err, &blocked) {
		t.Fatalf("direct final decision without gates = %v, want SuspensionBlockedError", err)
	}
	if got := scalarString(t, s.store, `SELECT state FROM type_registration WHERE reference = $1`, vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("account after direct final decision = %q, want active", got)
	}
	var transitionErr error
	if err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		data, err := s.svc.loadTypeActionContext(ctx, tx, "", vat.Reference)
		if err != nil {
			return err
		}
		_, transitionErr = s.svc.transitionTypeStatus(ctx, tx, data, TypeStatusRequest{
			ProposedState: TypeStatusProposalSuspended, Reference: "typeregstat-direct",
		}, fixedInstant, today)
		return nil
	}); err != nil {
		t.Fatalf("direct transition probe tx: %v", err)
	}
	if !errors.Is(transitionErr, ErrSuspensionClearanceRequired) {
		t.Fatalf("direct status transition to suspended error = %v, want ErrSuspensionClearanceRequired", transitionErr)
	}
	if got := e3fCaseState(t, s, c.Reference); got != SuspensionCaseStateOpened {
		t.Fatalf("case state after blocked direct path = %q, want opened", got)
	}
}

func TestE3fGateValidationAndErrors(t *testing.T) {
	t.Parallel()
	fx, _, caseRef := e3fOpenPendingCase(t, "000000913", "Zane", "Zulu")
	s := fx.s
	bad := s.request(t, tokenCheckerFields, http.MethodPost,
		"/api/v1/suspension-cases/"+caseRef+"/checks/open_cases", `{"outcome":"maybe"}`, "")
	assertStatus(t, bad, http.StatusUnprocessableEntity)
	unauthorised := s.request(t, tokenMakerA, http.MethodPost,
		"/api/v1/suspension-cases/"+caseRef+"/checks/open_cases", `{"outcome":"passed"}`, "")
	assertStatus(t, unauthorised, http.StatusForbidden)
	missing := s.request(t, tokenCheckerFields, http.MethodPost,
		"/api/v1/suspension-cases/suspcase-missing/checks/open_cases", `{"outcome":"passed"}`, "")
	assertStatus(t, missing, http.StatusNotFound)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM suspension_check WHERE case_ref = $1`, caseRef); got != 0 {
		t.Fatalf("checks after rejected gate requests = %d, want 0", got)
	}
}

func decodeJSONForTest(rec *httptest.ResponseRecorder, target any) error {
	return json.Unmarshal(rec.Body.Bytes(), target)
}
