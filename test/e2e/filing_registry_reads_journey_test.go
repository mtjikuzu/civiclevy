package e2e

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

func startRealFilingApp(t *testing.T, name string) *app {
	t.Helper()
	return startAppWithDelivery(t, newTestDatabase(t, name).url, nil, deliveryStepped,
		map[string]string{wiring.FilingModeEnv: string(wiring.FilingModeReal)})
}

func proposeSuspensionRequest(t *testing.T, a *app, tin, registrationRef, day string) journeyTypeStatusRequest {
	t.Helper()
	resp := journeyCall(t, a, "propose suspension", http.MethodPost,
		"/api/v1/taxpayers/"+tin+"/tax-types/"+registrationRef+"/status-requests",
		testTokenApplicant1, journeyBody(t, "propose suspension", map[string]any{
			"revision": 1, "proposed_state": "suspended",
			"reason": "real Filing registry check", "event_date": day,
		}))
	journeyStatus(t, "propose suspension", resp, http.StatusOK)
	var request journeyTypeStatusRequest
	journeyDecode(t, "propose suspension", resp, &request)
	return request
}

func filingOverdueObligation(t *testing.T, a *app, token, registrationRef string) filing.ObligationView {
	t.Helper()
	page := journeyDecodeResponse[filing.ObligationPage](t, "list obligations",
		a.filingSubmitCall(t, "list obligations", http.MethodGet,
			"/api/v1/registrations/"+registrationRef+"/obligations", token, "", ""),
		http.StatusOK)
	for _, obligation := range page.Obligations {
		if obligation.State == "overdue" {
			return obligation
		}
	}
	t.Fatalf("registration %s has no overdue obligation: %+v", registrationRef, page.Obligations)
	return filing.ObligationView{}
}

// TestFilingF2oOutstandingReturnsUseRealFilingThroughHTTP proves the registry
// reads an overdue unfiled period from real Filing when real Filing is
// selected: a proposed suspension captures the period with its effective due
// date, while simulated Filing stays the default.
func TestFilingF2oOutstandingReturnsUseRealFilingThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startRealFilingApp(t, "filingf2ooutstanding")
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)

	clk := newFilingClock(t, a)
	clk.toDay("2027-01-21")
	overdue := filingOverdueObligation(t, a, testTokenApplicant1, vat.Reference)
	resp := journeyCall(t, a, "propose suspension", http.MethodPost,
		"/api/v1/taxpayers/"+fx.TIN+"/tax-types/"+vat.Reference+"/status-requests",
		testTokenApplicant1, journeyBody(t, "propose suspension", map[string]any{
			"revision": 1, "proposed_state": "suspended",
			"reason": "real Filing registry check", "event_date": "2027-01-21",
		}))
	journeyStatus(t, "propose suspension", resp, http.StatusOK)
	var response struct {
		Reference          string                           `json:"reference"`
		OutstandingReturns []registration.OutstandingReturn `json:"outstanding_returns"`
	}
	journeyDecode(t, "propose suspension", resp, &response)
	want := registration.OutstandingReturn{
		Obligation: overdue.Reference, PeriodStart: overdue.PeriodStart,
		PeriodEnd: overdue.PeriodEnd, DueDate: overdue.EffectiveDueDate,
	}
	if len(response.OutstandingReturns) != 1 || response.OutstandingReturns[0] != want {
		t.Fatalf("captured outstanding returns = %+v, want [%+v]",
			response.OutstandingReturns, want)
	}
}

// TestFilingF2oUnpostedReturnsUseRealFilingThroughHTTP proves a version in
// handed_over is reported to the registry's suspension check from real Filing,
// and stops being reported after Accounting's acknowledgement posts it.
func TestFilingF2oUnpostedReturnsUseRealFilingThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startRealFilingApp(t, "filingf2ounposted")
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)

	clk := newFilingClock(t, a)
	clk.toDay("2027-01-05")
	obligation := filingOpenObligation(t, a, testTokenApplicant1, vat.Reference)
	opened := filingSaveCleanDraft(t, a, testTokenApplicant1, obligation.Reference)
	journeyDecodeResponse[filing.ReturnVersionView](t, "submit return",
		a.filingSubmitCall(t, "submit return", http.MethodPost,
			"/api/v1/returns/"+opened.Reference+"/submission",
			testTokenApplicant1, `{"acknowledged_warnings":[]}`, "f2o-submit"),
		http.StatusCreated)
	if got := readJSONString(t, a.filingStore,
		`SELECT state FROM return_version WHERE "return" = $1 AND version_no = 1`,
		opened.Reference); got != filing.ReturnStateHandedOver {
		t.Fatalf("stored version state = %q, want handed_over", got)
	}

	request := proposeSuspensionRequest(t, a, fx.TIN, vat.Reference, "2027-01-05")
	approved := journeyCall(t, a, "approve suspension request", http.MethodPost,
		"/api/v1/taxpayers/"+fx.TIN+"/tax-types/"+vat.Reference+
			"/status-requests/"+request.Reference+"/approve",
		testTokenCheckerA, journeyBody(t, "approve suspension request", map[string]any{
			"revision": 1, "reason": "clearance opened",
		}))
	journeyStatus(t, "approve suspension request", approved, http.StatusOK)
	var reg journeyTaxType
	journeyDecode(t, "approve suspension request", approved, &reg)
	if reg.Suspension == nil || reg.Suspension.CaseReference == "" {
		t.Fatalf("approved suspension has no case: %+v", reg)
	}
	caseRef := reg.Suspension.CaseReference

	clk.toDay("2027-01-06")
	gate := filingSuspensionGate(t, a, caseRef, "unposted_returns")
	if gate.Outcome != "failed" || !filingGateLists(gate.Detail, obligation.Reference) {
		t.Fatalf("unposted gate before acknowledgement = %+v, want failed listing %s",
			gate, obligation.Reference)
	}
	filingWaitPosted(t, a, opened.Reference)
	clk.toDay("2027-01-07")
	gate = filingSuspensionGate(t, a, caseRef, "unposted_returns")
	if gate.Outcome != "passed" || filingGateLists(gate.Detail, obligation.Reference) {
		t.Fatalf("unposted gate after acknowledgement = %+v, want passed without %s",
			gate, obligation.Reference)
	}
}

func filingSuspensionGate(t *testing.T, a *app, caseRef, kind string) journeySuspensionCheck {
	t.Helper()
	resp := journeyCall(t, a, "read suspension case", http.MethodGet,
		"/api/v1/suspension-cases/"+caseRef, testTokenCheckerA2, "")
	journeyStatus(t, "read suspension case", resp, http.StatusOK)
	var check journeySuspensionCaseCheck
	journeyDecode(t, "read suspension case", resp, &check)
	for _, gate := range check.Gates {
		if gate.Kind == kind {
			return gate
		}
	}
	t.Fatalf("suspension case %s has no gate %s: %+v", caseRef, kind, check.Gates)
	return journeySuspensionCheck{}
}

func filingGateLists(detail map[string]any, obligation string) bool {
	values, ok := detail["obligations"].([]any)
	if !ok {
		return false
	}
	for _, value := range values {
		if value == obligation {
			return true
		}
	}
	return false
}

func filingWaitPosted(t *testing.T, a *app, returnRef string) {
	t.Helper()
	for range 4 {
		a.dispatchPass(t)
		if readJSONString(t, a.filingStore,
			`SELECT state FROM return_version WHERE "return" = $1 AND version_no = 1`,
			returnRef) == filing.ReturnStatePosted {
			return
		}
	}
	t.Fatalf("return %s did not reach posted", returnRef)
}

// TestFilingF2oUnavailableStoreFailsClosedThroughHTTP proves an unavailable
// Filing store makes the registry operation refuse with its existing internal
// error instead of reading as no outstanding returns.
func TestFilingF2oUnavailableStoreFailsClosedThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startRealFilingApp(t, "filingf2ounavailable")
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)
	a.filingStore.Close()

	resp := journeyCall(t, a, "propose suspension", http.MethodPost,
		"/api/v1/taxpayers/"+fx.TIN+"/tax-types/"+vat.Reference+"/status-requests",
		testTokenApplicant1, journeyBody(t, "propose suspension", map[string]any{
			"revision": 1, "proposed_state": "suspended",
			"reason": "filing store unavailable", "event_date": "2026-12-15",
		}))
	journeyStatus(t, "propose suspension", resp, http.StatusInternalServerError)
}
