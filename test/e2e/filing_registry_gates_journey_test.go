package e2e

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

type j20GateSnapshot struct {
	Filing         filingSnapshotState
	Transfers      string
	StatusRequests int64
	Clearances     string
}

func j20Snapshot(t *testing.T, a *app) j20GateSnapshot {
	t.Helper()
	return j20GateSnapshot{
		Filing: filingSnapshot(t, a),
		Transfers: readJSONString(t, a.store,
			`SELECT COALESCE(string_agg(reference || ':' || state || ':' || revision, ','
			                           ORDER BY reference), '') FROM transfer_case`),
		StatusRequests: readJSONCount(t, a.store,
			`SELECT (SELECT count(*) FROM taxpayer_status_request) +
			        (SELECT count(*) FROM type_registration_status_request)`),
		Clearances: readJSONString(t, a.store,
			`SELECT COALESCE(string_agg(case_ref || ':' || state || ':' ||
			                           array_to_string(blocking_reasons, ','), ','
			                           ORDER BY case_ref), '') FROM deregistration_clearance`),
	}
}

func j20StartApp(t *testing.T, name, accountingDir string) *app {
	t.Helper()
	return startAppWithDelivery(t, newTestDatabase(t, name).url, nil, deliveryStepped,
		map[string]string{accountingFixtureDir: accountingDir})
}

func j20RegisterVAT(t *testing.T, a *app, setup registrationSetup,
	applicant string,
) (approvedTaxpayer, typeRegistration) {
	t.Helper()
	fx := registerAndApproveTaxpayer(t, a, setup)
	vat := activateVAT(t, a, fx, applicant, "")
	// Deliver each activation before setting up the next taxpayer. Daily work
	// needs both views in place when it derives overdue obligations.
	a.dispatchPass(t)
	if view := captureFilingView(t, a, vat.Reference); view.state != filing.ViewReady {
		t.Fatalf("VAT registration %s has Filing view state %q, want ready", vat.Reference, view.state)
	}
	return fx, vat
}

func j20Profile(base map[string]any, email, phone string) map[string]any {
	out := make(map[string]any, len(base))
	for key, value := range base {
		out[key] = value
	}
	out["contact"] = map[string]any{"email": email, "phone": phone}
	return out
}

func j20OpenRelocation(t *testing.T, a *app, tin string) string {
	t.Helper()
	resp := journeyCall(t, a, "open J20 relocation", http.MethodPost,
		"/api/v1/taxpayers/"+tin+"/transfers/relocation", testTokenApplicant1,
		j52RelocationBody(t, "registry gates before transfer"))
	journeyStatus(t, "open J20 relocation", resp, http.StatusOK)
	var transfer j52TransferCase
	journeyDecode(t, "open J20 relocation", resp, &transfer)
	if transfer.Reference == "" || transfer.State != "pending" {
		t.Fatalf("opened J20 transfer = %+v, want pending reference", transfer)
	}
	return transfer.Reference
}

func j20ApproveTransfer(t *testing.T, a *app, reference string) httpResult {
	t.Helper()
	return journeyCall(t, a, "approve J20 transfer", http.MethodPost,
		"/api/v1/transfers/"+reference+"/approve", "supervisor-a",
		journeyBody(t, "approve J20 transfer", map[string]any{"revision": 1}))
}

func j20RequireConflict(t *testing.T, step string, resp httpResult,
	pointer, reason, detail string,
) {
	t.Helper()
	problem := journeyProblemResponse(t, step, resp, http.StatusConflict)
	if len(problem.Errors) != 1 {
		t.Fatalf("%s errors = %+v, want exactly one %s %s",
			step, problem.Errors, pointer, reason)
	}
	issue := problem.Errors[0]
	if issue.Pointer != pointer || issue.Reason != reason ||
		strings.TrimSpace(issue.Detail) == "" || !strings.Contains(issue.Detail, detail) {
		t.Fatalf("%s error = %+v, want %s %s containing %q",
			step, issue, pointer, reason, detail)
	}
}

func j20AssertRefusedWithoutChange(t *testing.T, a *app, step string, resp httpResult,
	pointer, reason, detail string,
) {
	t.Helper()
	before := j20Snapshot(t, a)
	j20RequireConflict(t, step, resp, pointer, reason, detail)
	if after := j20Snapshot(t, a); after != before {
		t.Fatalf("%s refusal changed state:\nbefore=%+v\nafter=%+v", step, before, after)
	}
}

func j20WriteAccountingUnavailable(t *testing.T, dir string, unavailable bool) {
	t.Helper()
	path := filepath.Join(dir, "unavailable")
	if unavailable {
		if err := os.WriteFile(path, []byte("1"), 0o600); err != nil {
			t.Fatalf("write accounting unavailable fixture: %v", err)
		}
		return
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		t.Fatalf("remove accounting unavailable fixture: %v", err)
	}
}

func j20SubmitWhileUnavailable(t *testing.T, a *app, dir, obligation string) (string, time.Time) {
	t.Helper()
	opened := filingSaveCleanDraft(t, a, testTokenApplicant1, obligation)
	j20WriteAccountingUnavailable(t, dir, true)
	submitted := a.filingSubmitCall(t, "J20 owner submits December return", http.MethodPost,
		"/api/v1/returns/"+opened.Reference+"/submission", testTokenApplicant1,
		`{"acknowledged_warnings":[]}`, "j20-december-submit")
	journeyDecodeResponse[filing.ReturnVersionView](t, "J20 owner submits December return",
		submitted, http.StatusCreated)
	retry := a.dispatchWhileAccountingUnavailable(t)
	if got := readJSONString(t, a.filingStore,
		`SELECT state FROM return_version WHERE "return" = $1 AND version_no = 1`,
		opened.Reference); got != filing.ReturnStateHandedOver {
		t.Fatalf("J20 submitted version state = %q, want handed_over", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM return_version WHERE "return" = $1`, opened.Reference); got != 1 {
		t.Fatalf("J20 return version count = %d, want 1", got)
	}
	return opened.Reference, retry
}

func j20WithdrawTransfer(t *testing.T, a *app, reference string) {
	t.Helper()
	resp := journeyCall(t, a, "withdraw J20 transfer", http.MethodPost,
		"/api/v1/transfers/"+reference+"/withdraw", testTokenApplicant1,
		journeyBody(t, "withdraw J20 transfer", map[string]any{
			"revision": 1, "reason": "clear before closure",
		}))
	journeyStatus(t, "withdraw J20 transfer", resp, http.StatusOK)
	var withdrawn j52TransferCase
	journeyDecode(t, "withdraw J20 transfer", resp, &withdrawn)
	if withdrawn.State != "withdrawn" {
		t.Fatalf("withdrawn J20 transfer = %+v, want withdrawn", withdrawn)
	}
}

func j20ReturnsGate(t *testing.T, a *app, tin string) (outcome, reason string) {
	t.Helper()
	if err := a.store.QueryRow(t.Context(),
		`SELECT g.outcome, g.reason
		 FROM deregistration_clearance_gate g
		 JOIN deregistration_clearance c ON c.case_ref = g.case_ref
		 JOIN taxpayer t ON t.reference = c.taxpayer
		 WHERE t.tin = $1 AND g.gate_kind = 'unposted_returns'`, tin).
		Scan(&outcome, &reason); err != nil {
		t.Fatalf("read J20 deregistration returns gate: %v", err)
	}
	return outcome, reason
}

func j20TaxpayerRef(t *testing.T, a *app, tin string) string {
	t.Helper()
	return readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, tin)
}

func j20AssertDeregistrationClearancePasses(t *testing.T, a *app, fx approvedTaxpayer,
	vat typeRegistration,
) {
	t.Helper()
	ledgerPostThenNilReplace(t, a, vat.Reference, "J20-ZERO")
	requireLedgerZero(t, a, vat.Reference)
	verifyClosurePayout(t, a, fx.Application.TaxpayerRef)
	proposed := journeyCall(t, a, "propose J20 deregistration", http.MethodPost,
		"/api/v1/taxpayers/"+fx.TIN+"/status-requests", testTokenMakerA,
		journeyBody(t, "propose J20 deregistration", map[string]any{
			"revision": 1, "proposed_state": "deregistered",
			"reason": "cessation confirmed", "supporting_reference": "J20-CESS",
			"event_date":   "2027-02-02",
			"verification": documentaryClosureEvidence(t, "J20-CESS", "2027-02-02"),
		}))
	journeyStatus(t, "propose J20 deregistration", proposed, http.StatusOK)
	var request closureRequestView
	journeyDecode(t, "propose J20 deregistration", proposed, &request)
	outcome, reason := j20ReturnsGate(t, a, fx.TIN)
	if outcome != "passed" || reason != "no_outstanding_returns" {
		t.Fatalf("J20 returns gate = %s:%s, want passed:no_outstanding_returns", outcome, reason)
	}
	if got := readJSONString(t, a.store,
		`SELECT c.state FROM deregistration_clearance c
		 JOIN taxpayer t ON t.reference = c.taxpayer WHERE t.tin = $1`, fx.TIN); got != "cleared" {
		t.Fatalf("J20 deregistration clearance = %q, want cleared", got)
	}
	withdraw := journeyCall(t, a, "withdraw J20 deregistration", http.MethodPost,
		"/api/v1/taxpayers/"+fx.TIN+"/status-requests/"+request.Reference+"/withdraw",
		testTokenApplicant1, journeyBody(t, "withdraw J20 deregistration", map[string]any{
			"revision": 1, "reason": "continuing",
		}))
	journeyStatus(t, "withdraw J20 deregistration", withdraw, http.StatusOK)
	a.dispatchPass(t)
}

type j20SuspensionProposal struct {
	Reference          string                           `json:"reference"`
	OutstandingReturns []registration.OutstandingReturn `json:"outstanding_returns"`
	MonitorState       string                           `json:"monitor_state"`
}

func j20AssertSuspensionReadsRealOutstanding(t *testing.T, a *app, fx approvedTaxpayer,
	vat typeRegistration,
) {
	t.Helper()
	overdue := filingOverdueObligation(t, a, testTokenApplicant2, vat.Reference)
	proposed := journeyCall(t, a, "propose J20 suspension", http.MethodPost,
		"/api/v1/taxpayers/"+fx.TIN+"/tax-types/"+vat.Reference+"/status-requests",
		testTokenApplicant2, journeyBody(t, "propose J20 suspension", map[string]any{
			"revision": 1, "proposed_state": "suspended",
			"reason": "registry gates", "event_date": "2027-02-02",
		}))
	journeyStatus(t, "propose J20 suspension", proposed, http.StatusOK)
	var request j20SuspensionProposal
	journeyDecode(t, "propose J20 suspension", proposed, &request)
	want := registration.OutstandingReturn{
		Obligation: overdue.Reference, PeriodStart: overdue.PeriodStart,
		PeriodEnd: overdue.PeriodEnd, DueDate: overdue.EffectiveDueDate,
	}
	if len(request.OutstandingReturns) != 1 || request.OutstandingReturns[0] != want ||
		request.MonitorState != "monitoring" {
		t.Fatalf("J20 suspension proposal = %+v, want monitoring with [%+v]", request, want)
	}
	withdraw := journeyCall(t, a, "withdraw J20 suspension request", http.MethodPost,
		"/api/v1/taxpayers/"+fx.TIN+"/tax-types/"+vat.Reference+
			"/status-requests/"+request.Reference+"/withdraw", testTokenApplicant2,
		journeyBody(t, "withdraw J20 suspension request", map[string]any{
			"revision": 1, "reason": "continuing",
		}))
	journeyStatus(t, "withdraw J20 suspension request", withdraw, http.StatusOK)
}

func j20AssertDormancySeesAcceptedFiling(t *testing.T, a *app, clk *filingClock,
	fx approvedTaxpayer,
) {
	t.Helper()
	taxpayerRef := j20TaxpayerRef(t, a, fx.TIN)
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM taxpayer_activity WHERE taxpayer = $1 AND kind = $2`,
		taxpayerRef, registration.ActivityVATFiling); got != 1 {
		t.Fatalf("J20 filing activity rows = %d, want 1", got)
	}
	clk.toDay("2028-02-01")
}

func j20AssertDormancyOutcome(t *testing.T, a *app, fx approvedTaxpayer,
	status string, dormantRows int64,
) {
	t.Helper()
	if got := readJSONString(t, a.store,
		`SELECT status FROM taxpayer WHERE tin = $1`, fx.TIN); got != status {
		t.Fatalf("J20 taxpayer %s status = %q, want %s", fx.TIN, got, status)
	}
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'taxpayer_dormant'`,
		j20TaxpayerRef(t, a, fx.TIN)); got != dormantRows {
		t.Fatalf("J20 taxpayer %s dormancy history = %d, want %d", fx.TIN, got, dormantRows)
	}
}

// TestFilingJ20RegistryGatesThroughHTTP proves F3l on the production build
// with real Filing selected: an overdue unfiled period and a handed_over
// version block transfer approval with overdue_unfiled_period and
// unposted_return without changing state, a settled taxpayer's deregistration
// clearance passes, a suspension request reads the real outstanding period,
// and dormancy counts the accepted return as activity.
func TestFilingJ20RegistryGatesThroughHTTP(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	a := j20StartApp(t, "filingj20gates", dir)
	idleProfile := j20Profile(validOrganisationProfile(), "idle@example.test", "+12345679")
	fx1, vat1 := j20RegisterVAT(t, a, registrationSetup{}, "")
	fx2, vat2 := j20RegisterVAT(t, a, registrationSetup{
		Kind: "organisation", Applicant: testTokenApplicant2, Profile: idleProfile,
	}, testTokenApplicant2)

	clk := newFilingClock(t, a)
	clk.toDay("2027-02-02")
	overdue := filingOverdueObligation(t, a, testTokenApplicant1, vat1.Reference)

	transferRef := j20OpenRelocation(t, a, fx1.TIN)
	resp := j20ApproveTransfer(t, a, transferRef)
	j20AssertRefusedWithoutChange(t, a, "approve J20 transfer with overdue unfiled period", resp,
		"/overdue_periods", "overdue_unfiled_period", overdue.Reference)

	returnRef, retry := j20SubmitWhileUnavailable(t, a, dir, overdue.Reference)
	resp = j20ApproveTransfer(t, a, transferRef)
	j20AssertRefusedWithoutChange(t, a, "approve J20 transfer with handed_over return", resp,
		"/unposted_returns", "unposted_return", overdue.Reference)

	j20WriteAccountingUnavailable(t, dir, false)
	a.clock.Set(retry)
	filingWaitPosted(t, a, returnRef)
	j20WithdrawTransfer(t, a, transferRef)
	j20AssertDeregistrationClearancePasses(t, a, fx1, vat1)

	j20AssertSuspensionReadsRealOutstanding(t, a, fx2, vat2)
	j20AssertDormancySeesAcceptedFiling(t, a, clk, fx1)
	j20AssertDormancyOutcome(t, a, fx2, "dormant", 1)
	j20AssertDormancyOutcome(t, a, fx1, "active", 0)
	a.finishDelivery(t)
}
