package e2e

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

const (
	epFiledDay  = "2027-01-05"
	epDueDay    = "2027-01-20"
	epTaxAmount = "15000.00"
	epZero      = "0.00"
)

// epStartApp starts the production build with the registry reading the real
// Accounting ledger and Payments simulated, stepping delivery by hand.
func epStartApp(t *testing.T, label string) *app {
	t.Helper()
	env := map[string]string{
		wiring.BalanceSourceEnv: string(wiring.BalanceSourceAccounting),
		payments.ModeEnv:        payments.ModeSimulated,
	}
	return startAppWithClock(t, newTestDatabase(t, label).url, nil, deliveryStepped, env, newMutableClock(testInstant))
}

// epSendPayments sends one simulated Payments message and delivers it.
func epSendPayments(t *testing.T, a *app, key string, message map[string]any) {
	t.Helper()
	step := "payments " + key
	resp := a.filingSubmitCall(t, step, http.MethodPost, payments.Path, testTokenService, journeyBody(t, step, message), key)
	journeyStatus(t, step, resp, http.StatusCreated)
	a.dispatchPass(t)
	a.dispatchPass(t)
}

// epFileReturn files the clean VAT return of the filing journeys, due on the
// 20th, and waits for Accounting to acknowledge the handoff. The tax is posted
// and not paid.
func epFileReturn(t *testing.T, a *app, token, registrationRef, key string) {
	t.Helper()
	clk := newFilingClock(t, a)
	clk.atLocal(epFiledDay, "09:00:00")
	clk.runDailyWork()
	obligation := filingOpenObligation(t, a, token, registrationRef)
	if obligation.EffectiveDueDate != epDueDay {
		t.Fatalf("obligation due date = %s, want %s", obligation.EffectiveDueDate, epDueDay)
	}
	opened := filingSaveCleanDraft(t, a, token, obligation.Reference)
	submitted := a.filingSubmitCall(t, "file return", http.MethodPost,
		"/api/v1/returns/"+opened.Reference+"/submission", token, `{"acknowledged_warnings":[]}`, "ep-file-"+key)
	journeyStatus(t, "file return", submitted, http.StatusCreated)
	a.dispatchPass(t)
	a.dispatchPass(t)
	handoff := readJSONString(t, a.filingStore,
		`SELECT state FROM filing.liability_handoff WHERE "return" = $1`, opened.Reference)
	if handoff != filing.HandoffStateAcknowledged {
		t.Fatalf("handoff state = %s, want acknowledged", handoff)
	}
}

// epPayInFull clears the whole tax with a value date of the filing day.
func epPayInFull(t *testing.T, a *app, registrationRef, paymentRef string) {
	t.Helper()
	epSendPayments(t, a, "ep-pay-"+paymentRef, map[string]any{
		"message": payments.ActionPaymentCleared, "payment_reference": paymentRef,
		"amount": epTaxAmount, "currency": a.pack.Currency, "value_date": epFiledDay,
		"channel": "bank_transfer", "bank_account": "collections",
		"target": map[string]any{"registration_reference": registrationRef, "tax_type": "vat"},
	})
	if got := readJSONCount(t, a.accountingStore,
		`SELECT count(*) FROM receipt WHERE payment_reference = $1`, paymentRef); got != 1 {
		t.Fatalf("receipts for %s = %d, want 1", paymentRef, got)
	}
}

// epFileAndPayEarly files the return and clears the whole tax on the day it
// is filed.
func epFileAndPayEarly(t *testing.T, a *app, token, registrationRef, paymentRef string) {
	t.Helper()
	epFileReturn(t, a, token, registrationRef, paymentRef)
	epPayInFull(t, a, registrationRef, paymentRef)
}

// epAssertSettled reads the balance answer the registry and the office read
// and expects the early payment to have settled the tax exactly.
func epAssertSettled(t *testing.T, a *app, taxpayerRef, registrationRef string) {
	t.Helper()
	resp := journeyCall(t, a, "balance answer", http.MethodGet,
		a1sTaxpayersPath+taxpayerRef+"/account-balance", "accounting-a", "")
	balance := journeyDecodeResponse[accounting.ConsolidatedBalance](t, "balance answer", resp, http.StatusOK)
	for _, account := range balance.Accounts {
		if account.Registration != registrationRef {
			continue
		}
		if account.Kind != a1sKindNone || account.Amount != epZero || account.AvailableCredit != epZero ||
			account.ReservedCredit != epZero || account.Unpaid || account.Debit != account.Credit {
			t.Fatalf("balance on %s = %+v, want a settled liability with no credit", a.clock.Now().Format(time.DateOnly), account)
		}
		return
	}
	t.Fatalf("balance answer names no account for %s: %+v", registrationRef, balance.Accounts)
}

func epRefundRequests(t *testing.T, a *app) int64 {
	t.Helper()
	return readJSONCount(t, a.store, `SELECT count(*) FROM deregistration_refund_request`)
}

func epRefundTasks(t *testing.T, a *app) int64 {
	t.Helper()
	return readJSONCount(t, a.store,
		`SELECT count(*) FROM domain_events_outbox WHERE event_type = 'registry.tpn.refund_clearance'`)
}

// TestEarlyPaymentJourneyFileAndPayThenTransferAndDeregister files a return,
// pays it in full before its due date, and proves that the taxpayer is not
// shown a credit: office transfer raises no credit warning and deregistration
// succeeds without a refund request or refund task, before and after the day
// the tax falls due.
func TestEarlyPaymentJourneyFileAndPayThenTransferAndDeregister(t *testing.T) {
	t.Parallel()
	a := epStartApp(t, "early-pay-journey")
	closing := registerAndApproveTaxpayer(t, a, registrationSetup{Applicant: testTokenApplicant1})
	closingVAT := activateVAT(t, a, closing, testTokenApplicant1, testTokenCheckerA)
	moving := a1sRegisterOrganisation(t, a)
	a.dispatchPass(t)
	closingRef := readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, closing.TIN)

	epFileAndPayEarly(t, a, testTokenApplicant1, closingVAT.Reference, "PAY-EP-CLOSE")
	epFileAndPayEarly(t, a, testTokenApplicant2, moving.vat.reference, "PAY-EP-MOVE")
	epAssertSettled(t, a, closingRef, closingVAT.Reference)
	epAssertSettled(t, a, moving.taxpayerRef, moving.vat.reference)

	// Office transfer: no credit warning for a liability that is settled.
	handed := a1sApproveTransfer(t, a, a1sOpenRelocation(t, a, moving))
	if warning, ok := a1sBalanceWarning(handed.Warnings, a1sVAT); ok {
		t.Fatalf("transfer warnings = %+v, want no balance warning (found %+v)", handed.Warnings, warning)
	}

	// Deregistration passes before the due day with no refund asked for.
	caseRef, clearance := a1tProposeDeregistration(t, a, closing.TIN, "CESS-EP-JOURNEY")
	gate := a1tBalanceGate(t, clearance)
	if gate.Outcome != registration.SuspensionCheckPassed || gate.Reason != registration.DeregistrationReasonZeroBalance {
		t.Fatalf("balance gate before the due day = %+v, want passed zero_balance", gate)
	}
	entry := a1tBalanceEntry(t, gate, "vat")
	if entry["kind"] != registration.BalanceKindNone || entry["amount"] != epZero || entry["available_credit"] != epZero {
		t.Fatalf("vat balance entry = %+v", entry)
	}
	if requests, tasks := epRefundRequests(t, a), epRefundTasks(t, a); requests != 0 || tasks != 0 {
		t.Fatalf("refund requests = %d, refund tasks = %d, want none", requests, tasks)
	}

	// The balance does not change when the tax falls due, and the daily
	// recheck of the open case still passes the balance gate.
	dueClock := newFilingClock(t, a)
	dueClock.atLocal(epDueDay, "09:00:00")
	dueClock.runDailyWork()
	epAssertSettled(t, a, closingRef, closingVAT.Reference)
	clearance, err := a.services.Registration.GetDeregistrationClearance(t.Context(), caseRef)
	if err != nil {
		t.Fatalf("read deregistration clearance on the due day: %v", err)
	}
	if gate := a1tBalanceGate(t, clearance); gate.Outcome != registration.SuspensionCheckPassed ||
		gate.Reason != registration.DeregistrationReasonZeroBalance {
		t.Fatalf("balance gate on the due day = %+v, want passed zero_balance", gate)
	}
	approved := journeyCall(t, a, "approve deregistration", http.MethodPost,
		fmt.Sprintf("/api/v1/taxpayers/%s/status-requests/%s/approve", closing.TIN, caseRef),
		testTokenCheckerA, `{"revision":1,"reason":"clearance passed"}`)
	journeyStatus(t, "approve deregistration", approved, http.StatusOK)
	if got := readJSONString(t, a.store, `SELECT status FROM taxpayer WHERE reference = $1`, closingRef); got != "deregistered" {
		t.Fatalf("taxpayer status = %q, want deregistered", got)
	}
	if requests, tasks := epRefundRequests(t, a), epRefundTasks(t, a); requests != 0 || tasks != 0 {
		t.Fatalf("after approval refund requests = %d, refund tasks = %d, want none", requests, tasks)
	}
}

func epConsolidatedBalance(t *testing.T, a *app, taxpayerRef string) accounting.ConsolidatedBalance {
	t.Helper()
	resp := journeyCall(t, a, "balance answer", http.MethodGet,
		a1sTaxpayersPath+taxpayerRef+"/account-balance", "accounting-a", "")
	return journeyDecodeResponse[accounting.ConsolidatedBalance](t, "balance answer", resp, http.StatusOK)
}

// epAssertRefundedClean expects a credit that was refunded in full to read as
// nothing owed and nothing left to refund, whichever side of the day the
// credit takes effect the answer is read.
func epAssertRefundedClean(t *testing.T, a *app, taxpayerRef, registrationRef, when string) {
	t.Helper()
	balance := epConsolidatedBalance(t, a, taxpayerRef)
	if balance.Balance != epZero || balance.CollectableArrears != epZero || balance.RefundableNetCredit != epZero {
		t.Fatalf("consolidated balance %s = %+v, want nothing owed and nothing refundable", when, balance)
	}
	for _, account := range balance.Accounts {
		if account.Registration != registrationRef {
			continue
		}
		if account.Kind != a1sKindNone || account.Amount != epZero || account.AvailableCredit != epZero || account.Unpaid {
			t.Fatalf("balance %s = %+v, want a refunded credit that owes nothing", when, account)
		}
		return
	}
	t.Fatalf("balance answer %s names no account for %s: %+v", when, registrationRef, balance.Accounts)
}

// TestEarlyRefundJourneyNeverShowsADebit refunds a 60000.00 credit before the
// day it takes effect and proves the balance never reads as a debit or as
// collectable arrears, before or after that day.
func TestEarlyRefundJourneyNeverShowsADebit(t *testing.T) {
	t.Parallel()
	a := epStartApp(t, "early-refund-journey")
	party := a1sRegisterIndividual(t, a)
	a.dispatchPass(t)
	newFilingClock(t, a).atLocal(epFiledDay, "09:00:00")

	// A refund return assessed on the 5th takes effect on the 20th.
	a1sApplyHandoff(t, a, party.vat.firstPosting("refund-claim", -6000000, epDueDay))
	account := party.vat.accountRef()
	epSendPayments(t, a, "ep-reserve", map[string]any{
		"message": "refund_reservation_requested", "refund_reference": "REF-EARLY",
		"account_reference": account, "amount": "60000.00",
	})
	epSendPayments(t, a, "ep-approve", map[string]any{
		"message": "refund_approved", "refund_reference": "REF-EARLY", "amount": "60000.00",
	})
	epSendPayments(t, a, "ep-disburse", map[string]any{
		"message": "refund_disbursed", "refund_reference": "REF-EARLY", "amount": "60000.00", "bank_account": "refunds",
	})
	if got := readJSONCount(t, a.accountingStore, `SELECT count(*) FROM refund_payable WHERE refund_reference = 'REF-EARLY' AND state = 'settled'`); got != 1 {
		t.Fatalf("settled refund payables = %d, want 1", got)
	}

	epAssertRefundedClean(t, a, party.taxpayerRef, party.vat.reference, "before the credit takes effect")
	newFilingClock(t, a).atLocal(epDueDay, "09:00:00")
	epAssertRefundedClean(t, a, party.taxpayerRef, party.vat.reference, "on the day the credit takes effect")
}
