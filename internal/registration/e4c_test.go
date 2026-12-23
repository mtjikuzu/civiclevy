package registration

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

type e4cFixture struct {
	s      *testServer
	app    Application
	vat    TypeRegistration
	filing *LocalSuspensionFilingAdapter
	open   *LocalOpenCasesAdapter
	clock  *mutableClock
}

// newE4cFixture starts with posted zero balance evidence for its VAT
// registration on the fixture day.
func newE4cFixture(t *testing.T, number, given, family string) *e4cFixture {
	t.Helper()
	fx := newE4cFixtureWithoutBalance(t, number, given, family)
	seedZeroBalances(t, fx.s, fx.vat.Reference)
	return fx
}

// newE4cFixtureWithoutBalance starts with no balance evidence, as the shipped
// binary does until Accounting posts a snapshot.
func newE4cFixtureWithoutBalance(t *testing.T, number, given, family string) *e4cFixture {
	t.Helper()
	open := NewLocalOpenCasesAdapter()
	filing := NewLocalSuspensionFilingAdapter()
	s := newTestServerWith(t,
		WithOpenCasesPort(open), WithSuspensionFilingPort(filing))
	clk := useMutableClock(t, s)
	clk.Set(time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC))
	app := approveBusiness(t, s, number, given, family, "500000.00", []any{})
	active := activateTypes(t, s, app.Taxpayer.TIN, "2026-06-01", "vat")
	clk.Set(time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC))
	return &e4cFixture{
		s: s, app: app, vat: active["vat"],
		filing: filing, open: open, clock: clk,
	}
}

func e4cProposeDeregistration(t *testing.T, fx *e4cFixture, supporting string) TaxpayerStatusRequest {
	t.Helper()
	propose := proposeWithVerification(t, fx.s, fx.app.Taxpayer.TIN, TaxpayerStatusDeregistered,
		supporting, "2026-06-18", documentaryClosureVerification(supporting, "2026-06-18"))
	assertStatus(t, propose, http.StatusOK)
	return decodeTaxpayerStatusRequest(t, propose)
}

func e4cRunDaily(t *testing.T, fx *e4cFixture, requestID string) DueWorkResult {
	t.Helper()
	result, err := fx.s.svc.RunDailyWork(t.Context(), ScheduledServicePrincipal(), requestID)
	if err != nil {
		t.Fatalf("daily run %s: %v", requestID, err)
	}
	return result
}

func e4cTaskCount(t *testing.T, fx *e4cFixture, destination, action string) int64 {
	t.Helper()
	return scalarInt(t, fx.s.store,
		`SELECT count(*) FROM task_notice WHERE destination = $1 AND action = $2`,
		destination, action)
}

func e4cOutboxNoticeCount(t *testing.T, fx *e4cFixture, kind string) int64 {
	t.Helper()
	return scalarInt(t, fx.s.store,
		`SELECT count(*) FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'recipient' = $2`,
		outbox.EventType(kind), "principal-owner")
}

func e4cGate(t *testing.T, clearance DeregistrationClearance, kind string) DeregistrationGate {
	t.Helper()
	for _, gate := range clearance.Gates {
		if gate.Kind == kind {
			return gate
		}
	}
	t.Fatalf("gate %q missing from %+v", kind, clearance.Gates)
	return DeregistrationGate{}
}

func e4cClearance(t *testing.T, fx *e4cFixture, caseReference string) DeregistrationClearance {
	t.Helper()
	clearance, err := fx.s.svc.GetDeregistrationClearance(t.Context(), caseReference)
	if err != nil {
		t.Fatalf("get deregistration clearance: %v", err)
	}
	return clearance
}

func e4cAttemptApproval(t *testing.T, fx *e4cFixture, caseReference string) error {
	t.Helper()
	_, err := fx.s.svc.ApproveTaxpayerStatus(t.Context(), e4bChecker, "req-e4c-approve",
		fx.app.Taxpayer.TIN, caseReference,
		TypeStatusDecisionRequest{Reason: stringPtr("closure review")})
	return err
}

func e4cAssertBlockedApproval(t *testing.T, err error) {
	t.Helper()
	var blocked *DeregistrationClearanceBlockedError
	if !errors.As(err, &blocked) || !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("approval error = %v, want DeregistrationClearanceBlockedError conflict", err)
	}
}

func r4cAssertStatementAndPaymentNoticesOnce(t *testing.T, fx *e4cFixture, suffix string) {
	t.Helper()
	if got := e4cOutboxNoticeCount(t, fx, outbox.ActionDeregistrationStatement); got != 1 {
		t.Fatalf("statement notices%s = %d, want 1", suffix, got)
	}
	if got := e4cOutboxNoticeCount(t, fx, outbox.ActionDeregistrationPaymentNotice); got != 1 {
		t.Fatalf("payment notices%s = %d, want 1", suffix, got)
	}
}

func r4cAssertAuditAndCollectionOnce(t *testing.T, fx *e4cFixture, suffix string) {
	t.Helper()
	if got := e4cTaskCount(t, fx, DeregistrationTaskDestinationAudit, DeregistrationTaskActionOpenCase); got != 1 {
		t.Fatalf("audit tasks%s = %d, want 1", suffix, got)
	}
	if got := e4cTaskCount(t, fx, DeregistrationTaskDestinationCollection, DeregistrationTaskActionCollection); got != 1 {
		t.Fatalf("collection tasks%s = %d, want 1", suffix, got)
	}
	r4cAssertStatementAndPaymentNoticesOnce(t, fx, suffix)
}

func r4cAssertGate(t *testing.T, clearance DeregistrationClearance, kind, outcome, reason string) {
	t.Helper()
	gate := e4cGate(t, clearance, kind)
	if gate.Outcome != outcome || (reason != "" && gate.Reason != reason) {
		t.Fatalf("%s gate = %+v, want outcome %q reason %q", kind, gate, outcome, reason)
	}
}

func r4cAssertAllGatesFailingWithReason(t *testing.T, clearance DeregistrationClearance) {
	t.Helper()
	for _, kind := range []string{SuspensionCheckOpenCases, SuspensionCheckUnpostedReturns, SuspensionCheckBalances} {
		if gate := e4cGate(t, clearance, kind); gate.Outcome == SuspensionCheckPassed || gate.Reason == "" {
			t.Fatalf("%s gate = %+v, want failing with reason", kind, gate)
		}
	}
}

func r4cAssertRefundTasksAndRequests(t *testing.T, fx *e4cFixture, label, caseRef string, checkRequests bool) {
	t.Helper()
	if got := e4cTaskCount(t, fx, DeregistrationTaskDestinationAccounting, DeregistrationTaskActionRefund); got != 1 {
		t.Fatalf("refund tasks%s = %d, want 1", label, got)
	}
	if !checkRequests {
		return
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM deregistration_refund_request WHERE case_ref = $1`, caseRef); got != 1 {
		t.Fatalf("refund requests%s = %d, want 1", label, got)
	}
}

func r4cAssertApprovedDeregistered(t *testing.T, fx *e4cFixture, requestID, caseRef, reason string) {
	t.Helper()
	view, err := fx.s.svc.ApproveTaxpayerStatus(t.Context(), e4bChecker, requestID,
		fx.app.Taxpayer.TIN, caseRef, TypeStatusDecisionRequest{Reason: stringPtr(reason)})
	if err != nil || view.Status != TaxpayerStatusDeregistered {
		t.Fatalf("approval (%s) = %+v/%v", reason, view, err)
	}
}

func TestE4cCase1OpenAuditAndDebitRouteSeparatelyAndBlockClosure(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000951", "Una", "Umber")
	fx.open.SeedOpenCase(OpenCase{
		Reference: "audit-9001", TaxType: "vat", Kind: "audit", State: "open",
	})
	seedBalance(t, fx.s, fx.vat.Reference, unpaidDebit("200.00", "2026-06-18"))
	statusReq := e4cProposeDeregistration(t, fx, "CESS-E4C-1")

	r4cAssertAuditAndCollectionOnce(t, fx, "")

	clearance := e4cClearance(t, fx, statusReq.Reference)
	if !clearance.ClosureBlocked || clearance.State != DeregistrationClearanceStateBlocked {
		t.Fatalf("clearance = %+v, want blocked", clearance)
	}
	r4cAssertGate(t, clearance, SuspensionCheckOpenCases, SuspensionCheckFailed, DeregistrationReasonOpenCases)
	r4cAssertGate(t, clearance, SuspensionCheckBalances, SuspensionCheckFailed, DeregistrationReasonDebitAboveTolerance)
	r4cAssertGate(t, clearance, SuspensionCheckUnpostedReturns, SuspensionCheckPassed, "")

	for i := 0; i < 2; i++ {
		e4cRunDaily(t, fx, "req-e4c-daily-1")
	}
	r4cAssertAuditAndCollectionOnce(t, fx, " after rerun")

	e4cAssertBlockedApproval(t, e4cAttemptApproval(t, fx, statusReq.Reference))
	if got := scalarString(t, fx.s.store, `SELECT status FROM taxpayer WHERE tin = $1`, fx.app.Taxpayer.TIN); got != TaxpayerStatusActive {
		t.Fatalf("taxpayer status after blocked clearance = %q, want active", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT decision_state FROM taxpayer_status_request WHERE reference = $1`, statusReq.Reference); got != TypeStatusRequestPending {
		t.Fatalf("status request after blocked clearance = %q, want pending", got)
	}
}

func TestE4cCase2CreditRefundConfirmationClearsBalanceGateWithoutSecondTask(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000952", "Vera", "Vale")
	seedBalance(t, fx.s, fx.vat.Reference, creditBalance("50.00"))
	statusReq := e4cProposeDeregistration(t, fx, "CESS-E4C-2")

	r4cAssertRefundTasksAndRequests(t, fx, "", statusReq.Reference, false)
	refundRef := scalarString(t, fx.s.store,
		`SELECT reference FROM deregistration_refund_request WHERE case_ref = $1 AND tax_type = 'vat'`,
		statusReq.Reference)
	if refundRef != statusReq.Reference+"-refund-vat" {
		t.Fatalf("refund request reference = %q", refundRef)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT amount || ':' || currency || ':' || state FROM deregistration_refund_request WHERE reference = $1`,
		refundRef); got != "50.00:example:requested" {
		t.Fatalf("refund request details = %q", got)
	}

	e4cRunDaily(t, fx, "req-e4c-daily-2-pending")
	r4cAssertRefundTasksAndRequests(t, fx, " after pending rerun", statusReq.Reference, true)

	evidence := RefundSettlement{statusReq.Reference, fx.vat.Reference, refundRef}
	confirmed, err := fx.s.svc.ConfirmDeregistrationRefund(t.Context(),
		ScheduledServicePrincipal(), "req-e4c-confirm", evidence)
	if err != nil {
		t.Fatalf("confirm deregistration refund: %v", err)
	}
	if confirmed.State != DeregistrationRefundStateConfirmed || confirmed.ConfirmedAt == nil {
		t.Fatalf("confirmed refund = %+v", confirmed)
	}
	again, err := fx.s.svc.ConfirmDeregistrationRefund(t.Context(),
		ScheduledServicePrincipal(), "req-e4c-confirm-again", evidence)
	if err != nil || again.State != DeregistrationRefundStateConfirmed ||
		again.ConfirmedAt == nil || !again.ConfirmedAt.Equal(*confirmed.ConfirmedAt) {
		t.Fatalf("idempotent confirmation = %+v/%v", again, err)
	}

	e4cRunDaily(t, fx, "req-e4c-daily-2-confirmed")
	clearance := e4cClearance(t, fx, statusReq.Reference)
	if clearance.ClosureBlocked || clearance.State != DeregistrationClearanceStateCleared {
		t.Fatalf("clearance after confirmation = %+v, want cleared", clearance)
	}
	r4cAssertGate(t, clearance, SuspensionCheckBalances, SuspensionCheckPassed, DeregistrationReasonCreditRefundConfirmed)
	r4cAssertRefundTasksAndRequests(t, fx, " after confirmation rerun", statusReq.Reference, true)
	r4cAssertApprovedDeregistered(t, fx, "req-e4c-approve-2", statusReq.Reference, "clearance cleared")
}

func TestE4cCase3FiledUnpostedReturnRoutesReturnOfficerAndWaitsForPosting(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000953", "Wade", "Willow")
	fx.filing.SeedUnpostedReturn(fx.app.TaxpayerRef, "vat", UnpostedReturn{
		Obligation: "vat-2026-06", TaxType: "vat",
		UnpostedAt: time.Date(2026, 6, 17, 12, 0, 0, 0, time.UTC),
	})
	statusReq := e4cProposeDeregistration(t, fx, "CESS-E4C-3")

	if got := e4cTaskCount(t, fx, DeregistrationTaskDestinationReturnOfficer, DeregistrationTaskActionPostReturn); got != 1 {
		t.Fatalf("return officer tasks = %d, want 1", got)
	}
	clearance := e4cClearance(t, fx, statusReq.Reference)
	if !clearance.ClosureBlocked {
		t.Fatalf("clearance with unposted return = %+v, want blocked", clearance)
	}
	returnsGate := e4cGate(t, clearance, SuspensionCheckUnpostedReturns)
	if returnsGate.Outcome != SuspensionCheckFailed ||
		returnsGate.Reason != DeregistrationReasonUnpostedReturn {
		t.Fatalf("returns gate = %+v", returnsGate)
	}
	if got := e4cGate(t, clearance, SuspensionCheckOpenCases).Outcome; got != SuspensionCheckPassed {
		t.Fatalf("open cases gate outcome = %q, want passed", got)
	}
	if got := e4cGate(t, clearance, SuspensionCheckBalances).Outcome; got != SuspensionCheckPassed {
		t.Fatalf("balances gate outcome = %q, want passed", got)
	}

	e4cAssertBlockedApproval(t, e4cAttemptApproval(t, fx, statusReq.Reference))
	e4cRunDaily(t, fx, "req-e4c-daily-3-blocked")
	if got := e4cTaskCount(t, fx, DeregistrationTaskDestinationReturnOfficer, DeregistrationTaskActionPostReturn); got != 1 {
		t.Fatalf("return officer tasks after rerun = %d, want 1", got)
	}

	fx.filing.MarkPosted(fx.app.TaxpayerRef, "vat", "vat-2026-06")
	e4cRunDaily(t, fx, "req-e4c-daily-3-posted")
	clearance = e4cClearance(t, fx, statusReq.Reference)
	if clearance.ClosureBlocked || clearance.State != DeregistrationClearanceStateCleared {
		t.Fatalf("clearance after posting = %+v, want cleared", clearance)
	}
	returnsGate = e4cGate(t, clearance, SuspensionCheckUnpostedReturns)
	if returnsGate.Outcome != SuspensionCheckPassed ||
		returnsGate.Reason != DeregistrationReasonNoOutstandingReturns {
		t.Fatalf("returns gate after posting = %+v", returnsGate)
	}
	view, err := fx.s.svc.ApproveTaxpayerStatus(t.Context(), e4bChecker, "req-e4c-approve-3",
		fx.app.Taxpayer.TIN, statusReq.Reference,
		TypeStatusDecisionRequest{Reason: stringPtr("return posted")})
	if err != nil || view.Status != TaxpayerStatusDeregistered {
		t.Fatalf("approval after posting = %+v/%v", view, err)
	}
}

func TestE4cGateIsolationAndIdempotentReruns(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000954", "Xena", "Xray")
	fx.open.SeedOpenCase(OpenCase{
		Reference: "objection-100", TaxType: "vat", Kind: "objection", State: "open",
	})
	fx.open.SeedOpenCase(OpenCase{
		Reference: "enforcement-200", TaxType: "vat", Kind: "enforcement", State: "open",
	})
	fx.filing.SeedUnpostedReturn(fx.app.TaxpayerRef, "vat", UnpostedReturn{
		Obligation: "vat-2026-06", TaxType: "vat",
		UnpostedAt: time.Date(2026, 6, 17, 12, 0, 0, 0, time.UTC),
	})
	seedBalance(t, fx.s, fx.vat.Reference, unpaidDebit("200.00", "2026-06-18"))
	statusReq := e4cProposeDeregistration(t, fx, "CESS-E4C-4")

	for i := 0; i < 2; i++ {
		e4cRunDaily(t, fx, "req-e4c-daily-4")
	}
	expected := []struct {
		destination string
		action      string
	}{
		{DeregistrationTaskDestinationObjection, DeregistrationTaskActionOpenCase},
		{DeregistrationTaskDestinationEnforcement, DeregistrationTaskActionOpenCase},
		{DeregistrationTaskDestinationReturnOfficer, DeregistrationTaskActionPostReturn},
		{DeregistrationTaskDestinationCollection, DeregistrationTaskActionCollection},
	}
	for _, item := range expected {
		if got := e4cTaskCount(t, fx, item.destination, item.action); got != 1 {
			t.Fatalf("%s/%s tasks = %d, want 1", item.destination, item.action, got)
		}
	}
	r4cAssertStatementAndPaymentNoticesOnce(t, fx, "")
	if got := e4cTaskCount(t, fx, DeregistrationTaskDestinationAccounting, DeregistrationTaskActionRefund); got != 0 {
		t.Fatalf("refund tasks = %d, want 0", got)
	}
	clearance := e4cClearance(t, fx, statusReq.Reference)
	if !clearance.ClosureBlocked {
		t.Fatalf("clearance with every gate failing = %+v, want blocked", clearance)
	}
	r4cAssertAllGatesFailingWithReason(t, clearance)

	fx.open.CloseOpenCase("vat", "objection-100")
	fx.open.CloseOpenCase("vat", "enforcement-200")
	fx.filing.MarkPosted(fx.app.TaxpayerRef, "vat", "vat-2026-06")
	seedBalance(t, fx.s, fx.vat.Reference, zeroBalance())
	e4cRunDaily(t, fx, "req-e4c-daily-4-cleared")
	clearance = e4cClearance(t, fx, statusReq.Reference)
	if clearance.ClosureBlocked || clearance.State != DeregistrationClearanceStateCleared {
		t.Fatalf("clearance after all gates clear = %+v, want cleared", clearance)
	}
	r4cAssertApprovedDeregistered(t, fx, "req-e4c-approve-4", statusReq.Reference, "all gates clear")
}

func TestE4cBalanceToleranceUsesPackPolicyAndCurrency(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000955", "Yara", "Yew")
	fx.s.svc.pack.Deregistration.BalanceTolerance = "250.00"
	seedBalance(t, fx.s, fx.vat.Reference, unpaidDebit("200.00", "2026-06-18"))
	statusReq := e4cProposeDeregistration(t, fx, "CESS-E4C-5")

	clearance := e4cClearance(t, fx, statusReq.Reference)
	if clearance.ClosureBlocked {
		t.Fatalf("clearance with debit within tolerance = %+v, want not blocked", clearance)
	}
	balanceGate := e4cGate(t, clearance, SuspensionCheckBalances)
	if balanceGate.Outcome != SuspensionCheckPassed ||
		balanceGate.Reason != DeregistrationReasonDebitWithinTolerance {
		t.Fatalf("balances gate within tolerance = %+v", balanceGate)
	}
	if balanceGate.Detail["tolerance"] != "250.00" || balanceGate.Detail["currency"] != "example" {
		t.Fatalf("balances gate detail = %+v", balanceGate.Detail)
	}
	if got := e4cTaskCount(t, fx, DeregistrationTaskDestinationCollection, DeregistrationTaskActionCollection); got != 0 {
		t.Fatalf("collection tasks within tolerance = %d, want 0", got)
	}
	if got := e4cOutboxNoticeCount(t, fx, outbox.ActionDeregistrationStatement); got != 0 {
		t.Fatalf("statement notices within tolerance = %d, want 0", got)
	}
	if got := e4cOutboxNoticeCount(t, fx, outbox.ActionDeregistrationPaymentNotice); got != 0 {
		t.Fatalf("payment notices within tolerance = %d, want 0", got)
	}
}

func TestE4cRefundConfirmationAndClearanceReadEdgeCases(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000956", "Zane", "Zephyr")
	if _, err := fx.s.svc.GetDeregistrationClearance(t.Context(), "missing"); !errors.Is(err, ErrDeregistrationClearanceNotFound) {
		t.Fatalf("missing clearance read = %v, want not found", err)
	}
	if _, err := fx.s.svc.ConfirmDeregistrationRefund(t.Context(), auth.Principal{}, "req",
		RefundSettlement{"missing", fx.vat.Reference, "missing"}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous refund confirmation = %v, want forbidden", err)
	}
	if _, err := fx.s.svc.ConfirmDeregistrationRefund(t.Context(), e4bMaker, "req",
		RefundSettlement{"missing", fx.vat.Reference, "missing"}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("maker refund confirmation = %v, want forbidden", err)
	}
	if _, err := fx.s.svc.ConfirmDeregistrationRefund(t.Context(), ScheduledServicePrincipal(), "req",
		RefundSettlement{}); !errors.Is(err, ErrDeregistrationRefundNotFound) {
		t.Fatalf("blank refund confirmation = %v, want not found", err)
	}
	if _, err := fx.s.svc.ConfirmDeregistrationRefund(t.Context(), ScheduledServicePrincipal(), "req",
		RefundSettlement{"missing", fx.vat.Reference, "missing"}); !errors.Is(err, ErrDeregistrationRefundNotFound) {
		t.Fatalf("missing refund confirmation = %v, want not found", err)
	}
}
