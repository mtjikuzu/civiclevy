package e2e

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

const (
	paymentFamilyDueDay        = "2026-12-10"
	paymentFamilyCollections   = "collections"
	paymentFamilyCash          = "cash"
	paymentFamilyTakeoverPath  = "/api/v1/payment-sender-families/clearing/takeover"
	paymentFamilyProblemPath   = "/api/v1/problem-payments/"
	paymentFamilyTakeoverStep  = "clearing family takeover"
	paymentFamilyBackfillError = "backfill_incomplete"
	paymentFamilyWorkInFlight  = "work_in_flight"
	paymentFamilySwitched      = "family_switched"
	paymentFamilyProblemReport = "payment_problem_reported"
	paymentFamilyPaymentAction = "payment_cleared"
	paymentFamilyAmount        = "15000.00"
)

type paymentFamilyPayment struct {
	Channel         string
	BankAccount     string
	EntryReference  string
	Payer           string
	LiabilityAmount string
	PaymentAmount   string
}

var paymentFamilyPayments = []paymentFamilyPayment{
	{"bank_transfer", paymentFamilyCollections, "PF-ENTRY-1", "Family payer one", "120.00", "120.00"},
	{"mobile_money", paymentFamilyCollections, "PF-ENTRY-2", "Family payer two", "250.00", "250.00"},
	{"open_banking", paymentFamilyCollections, "PF-ENTRY-3", "Family payer three", "75.50", "75.50"},
	{"card", paymentFamilyCollections, "PF-ENTRY-4", "Family payer four", "400.00", "400.00"},
	{"cash", paymentFamilyCash, "PF-ENTRY-5", "Family payer five", "120.25", "100.00"},
	{"cheque", paymentFamilyCollections, "PF-ENTRY-6", "Family payer six", "60.00", "60.00"},
}

type paymentFamilySnapshot struct {
	Receipts    string
	Allocations string
	Balances    string
}

type paymentFamilySeed struct {
	payment paymentFamilyPayment
	liab    string
}

func paymentFamilyValueDay(a *app) string {
	return a.clock.Now().UTC().Format(time.DateOnly)
}

func paymentFamilyDrain(t *testing.T, a *app) {
	t.Helper()
	drainPaymentsDelivery(t, a)
}

func paymentFamilyBackfill(t *testing.T, a *app) {
	t.Helper()
	job := paymentsmodule.LiabilityBackfill{
		Store: a.services.PaymentsStore, Pack: a.pack, Clock: a.clock,
		Ledger: wiring.NewLedgerFacts(a.accountingStore, a.pack), PageSize: 2,
	}
	if err := job.Run(t.Context()); err != nil {
		t.Fatalf("run liability backfill: %v", err)
	}
}

func paymentFamilyReturnType(index int) string {
	return fmt.Sprintf("vat_family_%d", index)
}

func paymentFamilyPostAssessment(t *testing.T, a *app, party *a1sParty,
	returnType, amount string,
) {
	t.Helper()
	money, err := a.pack.Money(amount)
	if err != nil || money.MinorUnits() <= 0 {
		t.Fatalf("parse assessment amount %s: %v", amount, err)
	}
	payload := party.vat.firstPosting(returnType, money.MinorUnits(), paymentFamilyDueDay)
	payload["return_type"] = returnType
	a1sApplyHandoff(t, a, payload)
}

func paymentFamilyLiability(t *testing.T, a *app, returnType string) string {
	t.Helper()
	return readJSONString(t, a.accountingStore,
		`SELECT liability_reference FROM liability WHERE origin_reference = $1`, returnType)
}

func paymentFamilyOrder(t *testing.T, a *app, liability string) string {
	t.Helper()
	return readJSONString(t, a.services.PaymentsStore,
		`SELECT reference FROM payments.payment_order WHERE liability_reference = $1`, liability)
}

func paymentFamilyService(a *app) *paymentsmodule.PaymentService {
	return paymentsmodule.NewPaymentService(paymentsmodule.PaymentDeps{
		Store: a.services.PaymentsStore, Pack: a.pack, Clock: a.clock,
	})
}

func paymentFamilyActor() auth.Principal {
	return auth.Principal{
		ID:      domain.PrincipalID("principal-" + cast.PaymentsOfficer.Token),
		Roles:   []auth.Role{auth.Role(paymentsmodule.RolePaymentsOfficer)},
		Office:  "A",
		Offices: []auth.Office{"A"},
	}
}

func paymentFamilyRecordAndClear(t *testing.T, a *app, svc *paymentsmodule.PaymentService,
	payment paymentFamilyPayment, order, key string,
) paymentsmodule.Payment {
	t.Helper()
	actor := paymentFamilyActor()
	recorded, err := svc.Record(t.Context(), actor, "record-"+key,
		paymentsmodule.RecordPaymentRequest{
			Channel: payment.Channel, BankAccount: payment.BankAccount,
			ValueOn: paymentFamilyValueDay(a), Amount: payment.PaymentAmount,
			PayerReference: payment.Payer, PaymentReference: order,
			EntryReference: payment.EntryReference,
		})
	if err != nil {
		t.Fatalf("record module payment %s: %v", key, err)
	}
	cleared, err := svc.Clear(t.Context(), actor, "clear-"+key, recorded.Reference)
	if err != nil {
		t.Fatalf("clear module payment %s: %v", key, err)
	}
	return cleared
}

func paymentFamilySendSimulated(t *testing.T, a *app, index int,
	payment paymentFamilyPayment, registrationRef, liability string,
) {
	t.Helper()
	sendPaymentsMessage(t, a, fmt.Sprintf("family-payment-%d", index),
		paymentMessage(paymentsmodule.ActionPaymentCleared, map[string]any{
			"payment_reference": fmt.Sprintf("PF-PAY-%d", index),
			"amount":            payment.PaymentAmount,
			"currency":          a.pack.Currency,
			"value_date":        paymentFamilyValueDay(a),
			"channel":           payment.Channel,
			"bank_account":      payment.BankAccount,
			"payer_text":        payment.Payer,
			"target": map[string]any{
				"registration_reference": registrationRef,
				"tax_type":               a1sVAT,
				"liability_reference":    liability,
			},
		}))
}

func paymentFamilyTakeover(t *testing.T, a *app) {
	t.Helper()
	resp := journeyCall(t, a, paymentFamilyTakeoverStep, http.MethodPost,
		paymentFamilyTakeoverPath, cast.PaymentsOfficer.Token, "")
	family := journeyDecodeResponse[paymentsmodule.SenderFamily](t,
		paymentFamilyTakeoverStep, resp, http.StatusOK)
	if family.Family != "clearing" || family.State != paymentsmodule.SenderFamilyStateReal {
		t.Fatalf("clearing takeover = %+v, want real", family)
	}
}

func paymentFamilyAssertConflict(t *testing.T, a *app, reason, reference string) {
	t.Helper()
	resp := journeyCall(t, a, paymentFamilyTakeoverStep, http.MethodPost,
		paymentFamilyTakeoverPath, cast.PaymentsOfficer.Token, "")
	problem := journeyProblemResponse(t, paymentFamilyTakeoverStep, resp, http.StatusConflict)
	for _, issue := range problem.Errors {
		if issue.Pointer == "/" && issue.Reason == reason &&
			(reference == "" || strings.Contains(issue.Detail, reference)) {
			return
		}
	}
	t.Fatalf("takeover problem = %+v, want / %s containing %q", problem.Errors, reason, reference)
}

func paymentFamilyReadSnapshot(t *testing.T, a *app, party *a1sParty) paymentFamilySnapshot {
	t.Helper()
	return paymentFamilySnapshot{
		Receipts:    paymentFamilyReceipts(t, a),
		Allocations: paymentFamilyAllocations(t, a),
		Balances:    paymentFamilyBalances(t, a, party.taxpayerRef),
	}
}

func paymentFamilyReceipts(t *testing.T, a *app) string {
	t.Helper()
	return readJSONString(t, a.accountingStore, `SELECT COALESCE(string_agg(
		channel || '|' || bank_account || '|' || to_char(value_on,'YYYY-MM-DD') || '|' ||
		amount_minor::text || '|' || COALESCE(purpose,'') || '|' || COALESCE(tax_type,'') || '|' ||
		COALESCE(liability_reference,'') || '|' || COALESCE(payer_text,'') || '|' || state || '|' ||
		COALESCE(original_currency,'') || '|' || COALESCE(original_amount,'') || '|' ||
		COALESCE(settled_minor,0)::text || '|' ||
		CASE WHEN registration_reference IS NULL THEN '' ELSE 'registration' END
		, E'\n' ORDER BY channel, liability_reference, amount_minor, value_on), '')
		FROM receipt`)
}

func paymentFamilyAllocations(t *testing.T, a *app) string {
	t.Helper()
	return readJSONString(t, a.accountingStore, `SELECT COALESCE(string_agg(
		l.liability_reference || '|' || al.component || '|' || al.amount_minor::text || '|' ||
		al.policy::text || '|' || c.origin || '|' || to_char(c.effective_on,'YYYY-MM-DD') || '|' ||
		to_char(e.effective_on,'YYYY-MM-DD')
		, E'\n' ORDER BY l.liability_reference, al.component, al.amount_minor, al.policy::text), '')
		FROM allocation al
		JOIN liability l ON l.id = al.liability_id
		JOIN credit c ON c.id = al.credit_id
		JOIN ledger_entry e ON e.id = al.entry_id`)
}

func paymentFamilyBalances(t *testing.T, a *app, taxpayer string) string {
	t.Helper()
	balance := epConsolidatedBalance(t, a, taxpayer)
	var out strings.Builder
	fmt.Fprintf(&out, "%s|%s|%s|%s|%s|%t|%s",
		balance.Currency, balance.Balance, balance.CollectableArrears,
		balance.DisputedAmount, balance.RefundableNetCredit,
		balance.JournalLockHeld, balance.JournalLockRequest)
	for _, account := range balance.Accounts {
		fmt.Fprintf(&out, "\n%s|%s|%s|%d|%s|%s|%s|%s|%s|%s|%s|%t|%s|%s",
			account.Reference, account.TaxType, account.Currency, account.Revision,
			account.Debit, account.Credit, account.ReservedCredit, account.AvailableCredit,
			account.Amount, account.Kind, account.PaymentNoticeDate, account.Unpaid,
			account.NotYetDue, account.ActivePlan)
	}
	return out.String()
}

func paymentFamilySeedParity(t *testing.T, a *app,
	party *a1sParty,
) []paymentFamilySeed {
	t.Helper()
	seeds := make([]paymentFamilySeed, 0, len(paymentFamilyPayments))
	for index, payment := range paymentFamilyPayments {
		returnType := paymentFamilyReturnType(index)
		paymentFamilyPostAssessment(t, a, party, returnType, payment.LiabilityAmount)
		seeds = append(seeds, paymentFamilySeed{
			payment: payment, liab: paymentFamilyLiability(t, a, returnType),
		})
	}
	return seeds
}

func runPaymentFamilyParity(t *testing.T, label string, module bool) paymentFamilySnapshot {
	t.Helper()
	a := startSimulatedPayments(t, label, nil)
	party := a1sRegisterIndividual(t, a)
	paymentFamilyDrain(t, a)
	seeds := paymentFamilySeedParity(t, a, party)
	paymentFamilyBackfill(t, a)
	paymentFamilyDrain(t, a)
	if module {
		paymentFamilyTakeover(t, a)
	}
	svc := paymentFamilyService(a)
	for index, seed := range seeds {
		order := paymentFamilyOrder(t, a, seed.liab)
		if module {
			paymentFamilyRecordAndClear(t, a, svc, seed.payment, order,
				fmt.Sprintf("parity-%d", index))
			continue
		}
		paymentFamilySendSimulated(t, a, index, seed.payment, party.vat.reference, seed.liab)
	}
	paymentFamilyDrain(t, a)
	return paymentFamilyReadSnapshot(t, a, party)
}

func TestPaymentFamilyParityAcrossSimulatedAndModule(t *testing.T) {
	t.Parallel()
	simulated := runPaymentFamilyParity(t, "paymentfamilyparitysim", false)
	module := runPaymentFamilyParity(t, "paymentfamilyparitymodule", true)
	requirePaymentFamilyEqual(t, "receipts", simulated.Receipts, module.Receipts)
	requirePaymentFamilyEqual(t, "allocations", simulated.Allocations, module.Allocations)
	requirePaymentFamilyEqual(t, "balances", simulated.Balances, module.Balances)
	if got := len(strings.Split(simulated.Receipts, "\n")); got != len(paymentFamilyPayments) {
		t.Fatalf("receipts = %d, want %d", got, len(paymentFamilyPayments))
	}
}

func requirePaymentFamilyEqual(t *testing.T, label, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("ledger %s differ:\nsimulated:\n%s\nmodule:\n%s", label, got, want)
	}
}

func paymentFamilyOpenProblem(t *testing.T, a *app) string {
	t.Helper()
	return readJSONString(t, a.accountingStore, `SELECT p.problem_reference
		FROM problem_payment p JOIN receipt r ON r.id = p.receipt_id
		WHERE r.payment_reference = $1 AND p.state <> 'closed'`, "PF-PROB-PAY")
}

func paymentFamilyCloseProblem(t *testing.T, a *app, reference string) {
	t.Helper()
	body := journeyBody(t, "close problem payment", map[string]any{
		"decision": "close", "revision": 1, "reason": "custody resolved", "evidence": "EVIDENCE-1",
	})
	resp := journeyCall(t, a, "close problem payment", http.MethodPost,
		paymentFamilyProblemPath+reference+"/verification", cast.LedgerApprover.Token, body)
	journeyStatus(t, "close problem payment", resp, http.StatusOK)
}

func paymentFamilyProblemPayment(t *testing.T, a *app, party *a1sParty) {
	t.Helper()
	sendPaymentsMessage(t, a, "family-problem-payment", paymentMessage(paymentFamilyPaymentAction, map[string]any{
		"payment_reference": "PF-PROB-PAY", "amount": "120.00", "currency": a.pack.Currency,
		"value_date": paymentFamilyValueDay(a), "channel": "bank_transfer",
		"bank_account": paymentFamilyCollections, "payer_text": "Problem payer",
		"target": map[string]any{"registration_reference": party.vat.reference, "tax_type": a1sVAT},
	}))
}

func paymentFamilyReport() map[string]any {
	return paymentMessage(paymentFamilyProblemReport, map[string]any{
		"payment_reference": "PF-PROB-PAY", "class": "unclaimed", "source_party": "authority",
	})
}

func TestPaymentFamilyProblemDeliveryBeforeTakeover(t *testing.T) {
	t.Parallel()
	for _, retry := range []bool{false, true} {
		t.Run(fmt.Sprintf("retry=%t", retry), func(t *testing.T) {
			t.Parallel()
			a := startSimulatedPayments(t, "paymentfamilydelivery", nil)
			party := a1sRegisterIndividual(t, a)
			paymentFamilyDrain(t, a)
			paymentFamilyPostAssessment(t, a, party, "vat_family_takeover", "1120.00")
			paymentFamilyBackfill(t, a)
			if !retry {
				paymentFamilyProblemPayment(t, a, party)
			}
			paymentFamilyDrain(t, a)
			sendPaymentsMessage(t, a, "queued-report", paymentFamilyReport())
			var deadline time.Time
			if retry {
				// Evidence reached Accounting ahead of the payment it identifies.
				_, deadline = a.expectAccountingFailure(t, a.runDispatchPass(t), domain.ErrNotFound)
				paymentFamilyProblemPayment(t, a, party)
				paymentFamilyDrain(t, a)
			}
			paymentFamilyAssertConflict(t, a, paymentFamilyWorkInFlight, "PF-PROB-PAY")
			if retry {
				a.clock.Set(deadline)
			}
			paymentFamilyDrain(t, a)
			problem := paymentFamilyOpenProblem(t, a)
			paymentFamilyAssertConflict(t, a, paymentFamilyWorkInFlight, problem)
			paymentFamilyCloseProblem(t, a, problem)
			paymentFamilyDrain(t, a)
			paymentFamilyTakeover(t, a)

			body := journeyBody(t, "late report", paymentFamilyReport())
			resp := journeyCall(t, a, "late report", http.MethodPost,
				"/api/v1/simulated-payments/messages", testTokenService, body)
			p := journeyProblemResponse(t, "late report", resp, http.StatusForbidden)
			if len(p.Errors) != 1 || p.Errors[0].Reason != paymentFamilySwitched {
				t.Fatalf("late report = %+v", p.Errors)
			}
		})
	}
}

func TestPaymentFamilyTakeoverWithPriorLiabilityAndOpenProblem(t *testing.T) {
	t.Parallel()
	a := startSimulatedPayments(t, "paymentfamilytakeover", nil)
	party := a1sRegisterIndividual(t, a)
	paymentFamilyDrain(t, a)
	paymentFamilyPostAssessment(t, a, party, "vat_family_takeover", "1120.00")
	paymentFamilyProblemPayment(t, a, party)
	paymentFamilyDrain(t, a)
	sendPaymentsMessage(t, a, "family-open-problem", paymentFamilyReport())
	paymentFamilyDrain(t, a)
	problemRef := paymentFamilyOpenProblem(t, a)
	paymentFamilyAssertConflict(t, a, paymentFamilyWorkInFlight, problemRef)
	paymentFamilyCloseProblem(t, a, problemRef)
	paymentFamilyDrain(t, a)
	liability := paymentFamilyLiability(t, a, "vat_family_takeover")
	order := paymentFamilyOrder(t, a, liability)
	paymentFamilyAssertConflict(t, a, paymentFamilyBackfillError, "")
	paymentFamilyBackfill(t, a)
	paymentFamilyDrain(t, a)
	paymentFamilyTakeover(t, a)
	assertPaymentFamilySimulatedRefused(t, a)
	svc := paymentFamilyService(a)
	paymentFamilyRecordAndClear(t, a, svc, paymentFamilyPayment{
		Channel: "bank_transfer", BankAccount: paymentFamilyCollections,
		EntryReference: "PF-TAKE-PAY", Payer: "Takeover payer", PaymentAmount: "1000.00",
	}, order, "takeover")
	paymentFamilyDrain(t, a)
	if got := readJSONString(t, a.accountingStore,
		`SELECT settlement FROM liability WHERE liability_reference = $1`, liability); got != "settled" {
		t.Fatalf("pre-existing liability settlement = %q, want settled", got)
	}
	if got := readJSONString(t, a.services.PaymentsStore,
		`SELECT state FROM payments.payment_order WHERE reference = $1`, order); got != "paid" {
		t.Fatalf("pre-existing order state = %q, want paid", got)
	}
}

func assertPaymentFamilySimulatedRefused(t *testing.T, a *app) {
	t.Helper()
	before := readJSONCount(t, a.services.PaymentsStore,
		`SELECT count(*) FROM payments.outbox WHERE event_type = $1`, paymentsmodule.PaymentClearedType)
	body := journeyBody(t, "simulated clearing after switch", paymentMessage(paymentFamilyPaymentAction, map[string]any{
		"payment_reference": "PF-AFTER-SWITCH", "amount": "10.00", "currency": a.pack.Currency,
		"value_date": paymentFamilyValueDay(a), "channel": "bank_transfer",
		"bank_account": paymentFamilyCollections, "payer_text": "After switch",
		"target": map[string]any{"registration_reference": "CLREG-1", "tax_type": a1sVAT},
	}))
	resp, err := a.do(t.Context(), http.MethodPost, "/api/v1/simulated-payments/messages",
		testTokenService, body, "family-after-switch")
	if err != nil {
		t.Fatalf("simulated clearing after switch: %v", err)
	}
	problem := journeyProblemResponse(t, "simulated clearing after switch", resp, http.StatusForbidden)
	if len(problem.Errors) != 1 || problem.Errors[0].Reason != paymentFamilySwitched {
		t.Fatalf("simulated clearing after switch problem = %+v", problem.Errors)
	}
	after := readJSONCount(t, a.services.PaymentsStore,
		`SELECT count(*) FROM payments.outbox WHERE event_type = $1`, paymentsmodule.PaymentClearedType)
	if after != before {
		t.Fatalf("simulated clearing after switch appended %d events", after-before)
	}
}

func TestPaymentFamilyDeregistrationGateReadsLedger(t *testing.T) {
	t.Parallel()
	a := startSimulatedPayments(t, "paymentfamilyderegister", nil)
	paid := a1sRegisterIndividual(t, a)
	unpaid := a1sRegisterOrganisation(t, a)
	recordClosurePayoutBy(t, a, paid.taxpayerRef, "PAYOUT000011",
		paymentsmodule.PayoutAccountStateVerified, testTokenApplicant1)
	recordClosurePayoutBy(t, a, unpaid.taxpayerRef, "PAYOUT000012",
		paymentsmodule.PayoutAccountStateVerified, testTokenApplicant2)
	paymentFamilyDrain(t, a)
	paymentFamilyPostAssessment(t, a, paid, "vat_dereg_paid", paymentFamilyAmount)
	paymentFamilyPostAssessment(t, a, unpaid, "vat_dereg_unpaid", paymentFamilyAmount)
	paymentFamilyBackfill(t, a)
	paymentFamilyDrain(t, a)
	paymentFamilyTakeover(t, a)
	svc := paymentFamilyService(a)

	paidOrder := paymentFamilyOrder(t, a, paymentFamilyLiability(t, a, "vat_dereg_paid"))
	paymentFamilyRecordAndClear(t, a, svc, paymentFamilyPayment{
		Channel: "bank_transfer", BankAccount: paymentFamilyCollections,
		EntryReference: "PF-DEREG-PAID", Payer: "Paid taxpayer", PaymentAmount: paymentFamilyAmount,
	}, paidOrder, "dereg-paid")
	paymentFamilyDrain(t, a)
	paymentFamilyAssertZero(t, a, paid.tin, "CESS-PF-PAID")

	unpaidOrder := paymentFamilyOrder(t, a, paymentFamilyLiability(t, a, "vat_dereg_unpaid"))
	paymentFamilyRecordAndClear(t, a, svc, paymentFamilyPayment{
		Channel: "bank_transfer", BankAccount: paymentFamilyCollections,
		EntryReference: "PF-DEREG-UNPAID", Payer: "Unpaid taxpayer", PaymentAmount: paymentFamilyAmount,
	}, unpaidOrder, "dereg-unpaid")
	caseRef, clearance := a1tProposeDeregistration(t, a, unpaid.tin, "CESS-PF-UNPAID")
	gate := a1tBalanceGate(t, clearance)
	assertPaymentFamilyOwedGate(t, a, unpaid.vat.reference, gate)
	paymentFamilyDrain(t, a)
	newFilingClock(t, a).runDailyWork()
	updated, err := a.services.Registration.GetDeregistrationClearance(t.Context(), caseRef)
	if err != nil {
		t.Fatalf("read deregistration clearance after delivery: %v", err)
	}
	assertPaymentFamilyZeroGate(t, "CESS-PF-UNPAID", a1tBalanceGate(t, updated))
	a.finishDelivery(t)
}

func paymentFamilyAssertZero(t *testing.T, a *app, tin, support string) {
	t.Helper()
	_, clearance := a1tProposeDeregistration(t, a, tin, support)
	assertPaymentFamilyZeroGate(t, support, a1tBalanceGate(t, clearance))
}

func assertPaymentFamilyZeroGate(t *testing.T, label string, gate registration.DeregistrationGate) {
	t.Helper()
	if gate.Outcome != registration.SuspensionCheckPassed ||
		gate.Reason != registration.DeregistrationReasonZeroBalance {
		t.Fatalf("%s balance gate = %+v, want passed zero_balance", label, gate)
	}
	entry := a1tBalanceEntry(t, gate, a1sVAT)
	if entry["kind"] != registration.BalanceKindNone || entry["amount"] != epZero {
		t.Fatalf("%s vat balance entry = %+v, want zero balance", label, entry)
	}
}

func assertPaymentFamilyOwedGate(t *testing.T, a *app, registrationRef string,
	gate registration.DeregistrationGate,
) {
	t.Helper()
	if gate.Outcome != registration.SuspensionCheckFailed ||
		gate.Reason != registration.DeregistrationReasonDebitAboveTolerance {
		t.Fatalf("unpaid balance gate = %+v, want failed debit_above_tolerance", gate)
	}
	entry := a1tBalanceEntry(t, gate, a1sVAT)
	if entry["kind"] != registration.BalanceKindDebit || entry["amount"] != paymentFamilyAmount ||
		entry["unpaid"] != true {
		t.Fatalf("unpaid vat balance entry = %+v, want assessed tax owed", entry)
	}
	receipts := readJSONCount(t, a.accountingStore, `SELECT count(*) FROM receipt r
		JOIN credit c ON c.id = r.credit_id
		JOIN taxpayer_account a ON a.id = c.account_id
		WHERE a.registration_reference = $1`, registrationRef)
	if receipts != 0 {
		t.Fatalf("ledger receipts before delivery = %d, want 0", receipts)
	}
}
