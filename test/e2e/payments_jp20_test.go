package e2e

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	jp20Instalments   = 10
	jp20NoDown        = "0.00"
	jp20ArrearsLabel  = "jp20_arrears"
	jp20AccountPart   = "{account}"
	jp20PlanOrigin    = "plan"
	jp20Settled       = "settled"
	jp20PlanDay       = "2027-01-21"
	jp20PlanRate      = "0.01"
	jp20Track         = "standard"
	jp20Equal         = "equal_principal"
	jp20Arrears       = 500000
	jp20SmallArrears  = 80000
	jp20FirstPayment  = 55000
	jp20RestPayment   = 472500
	jp20DownPayment   = 100000
	jp20Total         = 527500
	jp20DownTotal     = 422000
	jp20DownShare     = "0.20"
	jp20ExpiryDays    = 31
	jp20OtherPaid     = 20000
	jp20RequestKey    = "jp20-plan-request"
	jp20PlansSuffix   = "/plans"
	jp20PlanPath      = "/api/v1/plans/"
	jp20TaxpayersPath = "/api/v1/taxpayers/"
	jp20AccountPath   = "/api/v1/taxpayer-accounts/"
)

// jp20World is one running application with the bank statement chain the
// plan payments are loaded through.
type jp20World struct {
	a           *app
	statementNo int
	opening     int64
}

// jp20Taxpayer is one taxpayer registered for VAT with its account.
type jp20Taxpayer struct {
	party   *a1sParty
	account string
}

type jp20Liability struct {
	LiabilityReference string `json:"liability_reference"`
	Origin             string `json:"origin"`
	OriginReference    string `json:"origin_reference"`
	Settlement         string `json:"settlement"`
	Assessed           string `json:"assessed"`
	Cleared            string `json:"cleared"`
	Open               string `json:"open"`
}

type jp20Account struct {
	Components []struct {
		Component string `json:"component"`
		Balance   string `json:"balance"`
	} `json:"components"`
}

// jp20Pack pins the plan rate at one percent a month and, when share is set,
// the down payment share.
func jp20Pack(share string) func(*countrypack.Pack) {
	return func(pack *countrypack.Pack) {
		acceptCamtCollections(pack)
		rate, err := domain.ParseDecimal(jp20PlanRate, pack.FractionalDigits)
		if err != nil {
			panic(err)
		}
		pack.Payments.Plans.InterestRates = countrypack.DatedTable[domain.Decimal]{
			{ID: "jp20-rate", From: "2026-01-01", Value: rate},
		}
		if share == "" {
			return
		}
		value, err := domain.ParseDecimal(share, pack.FractionalDigits)
		if err != nil {
			panic(err)
		}
		pack.Payments.Plans.DownPaymentShare = value
	}
}

func jp20Start(t *testing.T, label, share string) *jp20World {
	t.Helper()
	return &jp20World{a: startRealPayments(t, label, jp20Pack(share), nil)}
}

// registerT1 registers the standing company for VAT and income tax.
func (w *jp20World) registerT1(t *testing.T) jp20Taxpayer {
	t.Helper()
	fx := registerTaxpayerWithVAT(t, w.a, registrationSetup{
		Kind: "organisation", Applicant: cast.Taxpayer.Token, Checker: testTokenCheckerA,
	})
	party := a1sNewParty(t, w.a, fx, cast.Taxpayer.Token)
	a1sActivateType(party, a1sIncomeTax, "income_annual")
	paymentFamilyDrain(t, w.a)
	return jp20Taxpayer{party: party, account: party.vat.accountRef()}
}

// registerOther registers the one individual the simulated registry knows,
// next to the company, for VAT.
func (w *jp20World) registerOther(t *testing.T) jp20Taxpayer {
	t.Helper()
	profile := validIndividualProfile()
	profile["addresses"] = []any{map[string]any{
		"use": "physical", "first_line": "3 North Road", "locality": "Town",
		"region": "NORTH", "postal_code": "12345", "country": "HOME",
	}}
	profile["contact"] = map[string]any{
		"email": "jp20@example.test", "phone": "+12345679",
	}
	fx := registerTaxpayerWithVAT(t, w.a, registrationSetup{
		Applicant: cast.Taxpayer.Token, Profile: profile,
	})
	party := a1sNewParty(t, w.a, fx, cast.Taxpayer.Token)
	paymentFamilyDrain(t, w.a)
	return jp20Taxpayer{party: party, account: party.vat.accountRef()}
}

// File the actual return through the owner routes and wait for Accounting.
func fileVAT(t *testing.T, p *a1sParty, fields, key string) string {
	t.Helper()
	a := p.a
	ref := submitVAT(t, p, fields, key)
	a.finishDelivery(t)
	requireJourneyEqual(t, "filed VAT handoff", readJSONString(t, a.filingStore,
		`SELECT state FROM filing.liability_handoff WHERE "return"=$1`, ref), "acknowledged")
	return ref
}

func fileVATDebt(t *testing.T, p *a1sParty, key string, minor int64) {
	t.Helper()
	output := minor + 100000
	fields := journeyBody(t, key, map[string]string{
		"box_01_std_sales": jp20Money(output * 10), "box_02_output_vat": jp20Money(output),
		"box_03_input_vat": "1000.00", "box_04_import_vat": epZero, "box_05_net_tax_due": jp20Money(minor),
	})
	fileVAT(t, p, fields, key)
}

func jp20Minor(t *testing.T, amount string) int64 {
	t.Helper()
	minor, err := strconv.ParseInt(strings.Replace(amount, ".", "", 1), 10, 64)
	if err != nil {
		t.Fatalf("parse amount %q: %v", amount, err)
	}
	return minor
}

func jp20Money(minor int64) string {
	return fmt.Sprintf("%d.%02d", minor/100, minor%100)
}

func jp20Request(count int, method, down string) paymentsmodule.PlanSimulationRequest {
	return paymentsmodule.PlanSimulationRequest{
		Track: jp20Track, Instalments: count, Method: method, DownPayment: down,
	}
}

func (w *jp20World) simulate(t *testing.T, tp jp20Taxpayer, req paymentsmodule.PlanSimulationRequest) httpResult {
	t.Helper()
	path := strings.Replace(paymentsmodule.PlanSimulationsPath, jp20AccountPart, tp.account, 1)
	return journeyStepRequest(t, w.a, "T simulates a plan", http.MethodPost, path, cast.Taxpayer.Token, req)
}

func (w *jp20World) request(t *testing.T, tp jp20Taxpayer, key string,
	req paymentsmodule.PlanRequest,
) httpResult {
	t.Helper()
	path := strings.Replace(paymentsmodule.PlansPath, jp20AccountPart, tp.account, 1)
	resp, err := w.a.do(t.Context(), http.MethodPost, path, cast.Taxpayer.Token,
		journeyBody(t, "T requests a plan", req), key)
	if err != nil {
		t.Fatalf("T requests a plan: %v", err)
	}
	return resp
}

func jp20PlanRequest(down string, accepted bool) paymentsmodule.PlanRequest {
	return paymentsmodule.PlanRequest{
		Track: jp20Track, Instalments: jp20Instalments, Method: jp20Equal, DownPayment: down,
		AcceptedTerms: accepted,
	}
}

// requestAndSubmit saves a plan request and submits it, as the owner does.
func (w *jp20World) requestAndSubmit(t *testing.T, tp jp20Taxpayer, key string,
	req paymentsmodule.PlanRequest,
) paymentsmodule.Plan {
	t.Helper()
	draft := journeyDecodeResponse[paymentsmodule.Plan](t, "T requests a plan",
		w.request(t, tp, key, req), http.StatusCreated)
	if draft.State != paymentsmodule.PlanStateDraft {
		t.Fatalf("requested plan = %+v, want draft", draft)
	}
	return journeyDecodeResponse[paymentsmodule.Plan](t, "T submits the plan",
		journeyCall(t, w.a, "T submits the plan", http.MethodPost,
			jp20PlanPath+draft.Reference+"/submission", cast.Taxpayer.Token, `{}`), http.StatusOK)
}

func (w *jp20World) plans(t *testing.T, tp jp20Taxpayer) []paymentsmodule.PlanSummary {
	t.Helper()
	path := jp20TaxpayersPath + tp.party.taxpayerRef + jp20PlansSuffix
	return journeyDecodeResponse[[]paymentsmodule.PlanSummary](t, "list plans",
		journeyCall(t, w.a, "list plans", http.MethodGet, path, cast.Taxpayer.Token, ""), http.StatusOK)
}

func (w *jp20World) onlyPlan(t *testing.T, tp jp20Taxpayer) paymentsmodule.PlanSummary {
	t.Helper()
	plans := w.plans(t, tp)
	if len(plans) != 1 {
		t.Fatalf("plans of %s = %+v, want exactly one", tp.account, plans)
	}
	return plans[0]
}

func (w *jp20World) liabilities(t *testing.T, tp jp20Taxpayer) []jp20Liability {
	t.Helper()
	path := strings.Replace(accounting.AccountLiabilitiesPath, jp20AccountPart, tp.account, 1)
	return journeyDecodeResponse[[]jp20Liability](t, "ledger liabilities",
		journeyCall(t, w.a, "ledger liabilities", http.MethodGet, path, cast.LedgerMaker.Token, ""),
		http.StatusOK)
}

// ledgerBalance is the account's whole balance as the ledger's own API shows it.
func (w *jp20World) ledgerBalance(t *testing.T, tp jp20Taxpayer) int64 {
	t.Helper()
	account := journeyDecodeResponse[jp20Account](t, "ledger account",
		journeyCall(t, w.a, "ledger account", http.MethodGet, jp20AccountPath+tp.account,
			cast.LedgerMaker.Token, ""), http.StatusOK)
	var total int64
	for _, component := range account.Components {
		total += jp20Minor(t, component.Balance)
	}
	return total
}

// recalculate runs the ledger's recalculation job until its queue is empty,
// which a plan hold needs before the balance answer is complete again.
func (w *jp20World) recalculate(t *testing.T) {
	t.Helper()
	worker, err := accounting.NewJobWorker(t.Context(), w.a.accountingStore, w.a.clock)
	if err != nil {
		t.Fatalf("recalculation worker: %v", err)
	}
	for range 5 {
		run, err := worker.ProcessRecalculation(t.Context(), w.a.pack)
		if err != nil {
			t.Fatalf("recalculation: %v", err)
		}
		if run.ID == 0 {
			return
		}
	}
	t.Fatal("recalculation queue did not empty")
}

func (w *jp20World) planFacts(t *testing.T, tp jp20Taxpayer) accounting.PlanFacts {
	t.Helper()
	w.recalculate(t)
	facts, err := (accounting.PlanFactsQuery{Store: w.a.accountingStore, Pack: w.a.pack}).
		PlanFacts(t.Context(), tp.account, w.a.clock.Now())
	if err != nil {
		t.Fatalf("ledger plan facts: %v", err)
	}
	return facts
}

// payPlan issues a plan order for amount and pays it by bank transfer.
func (w *jp20World) payPlan(t *testing.T, plan, entry string, minor int64) {
	t.Helper()
	w.payPlanAs(t, cast.Taxpayer.Token, plan, entry, minor)
}

func (w *jp20World) payPlanAs(t *testing.T, owner, plan, entry string, minor int64) {
	t.Helper()
	order := journeyDecodeResponse[paymentsmodule.PaymentOrder](t, "T orders a plan payment",
		journeyStepRequest(t, w.a, "T orders a plan payment", http.MethodPost,
			paymentsmodule.PaymentOrdersPath, owner, paymentsmodule.CreatePaymentOrderRequest{
				Kind: paymentsmodule.PaymentOrderKindPlan, PlanReference: plan, Amount: jp20Money(minor),
			}), http.StatusCreated)
	if order.PlanReference != plan || order.Amount != jp20Money(minor) {
		t.Fatalf("plan order = %+v, want %s for plan %s", order, jp20Money(minor), plan)
	}
	w.payOrder(t, order.Reference, entry, minor)
}

// payOrder credits one statement line that carries the order's reference.
func (w *jp20World) payOrder(t *testing.T, order, entry string, minor int64) {
	t.Helper()
	w.statementNo++
	day := countrypack.StatutoryDay(w.a.pack, w.a.clock.Now())
	statement := camt053Statement(w.a.pack, camt053Spec{
		SequenceNo: w.statementNo, StatementOn: day, OpeningMinor: w.opening,
		Lines: []paymentFileLine{{
			Reference: entry, ValueOn: day, AmountMinor: minor,
			Text: "Bank transfer", CreditorReference: order,
		}},
	})
	w.opening += minor
	loadBankFile(t, w.a, cast.TreasuryOfficer.Token, bankFileAccount, statement)
}

const (
	jp20PublishedSQL = `SELECT count(*) FROM payments.outbox WHERE event_type = $1 AND subject = $2`
	jp20ScheduleSQL  = `SELECT count(*) FROM payments.outbox WHERE event_type = $1 AND subject = $2
		AND jsonb_array_length(data::jsonb->'schedule') = $3`
	jp20InstructionSQL = `SELECT count(*) FROM payments.outbox WHERE event_id = $1`
	jp20FinancedSQL    = `SELECT count(*) FROM payments.outbox WHERE event_id = $1
		AND data::jsonb->'covered_liabilities'->0->>'amount' = $2`
	jp20BookedSQL = `SELECT count(*) FROM accounting.outbox
		WHERE event_type = 'io.civiclevy.accounting.plan_booked' AND subject = $1`
)

func jp20InstructionID(plan string) string {
	return "instruction:" + paymentsmodule.PlanActivatedAction + ":" + plan
}

func (w *jp20World) payments(t *testing.T, query string, args ...any) int64 {
	t.Helper()
	return readJSONCount(t, w.a.services.PaymentsStore, query, args...)
}

func (w *jp20World) ledger(t *testing.T, query string, args ...any) int64 {
	t.Helper()
	return readJSONCount(t, w.a.accountingStore, query, args...)
}

func TestJP20SelfServicePlanPaidToCompletion(t *testing.T) {
	t.Parallel()
	t.Run("without a down payment", func(t *testing.T) {
		t.Parallel()
		jp20WithoutDownPayment(t)
	})
	t.Run("with a down payment", func(t *testing.T) {
		t.Parallel()
		jp20WithDownPayment(t)
	})
}

func jp20WithDownPayment(t *testing.T) {
	t.Helper()
	w := jp20Start(t, "paymentsjp20down", jp20DownShare)
	t2 := w.registerT1(t)
	other := w.registerOther(t)
	clk := newFilingClock(t, w.a)
	clk.toDay(epFiledDay)
	fileVATDebt(t, t2.party, jp20ArrearsLabel, jp20Arrears)
	fileVATDebt(t, other.party, "jp20-other", jp20Arrears)
	clk.toDay(jp20PlanDay)
	plan := jp20DownPaymentRequest(t, w, t2)
	order := jp20AwaitingDownPayment(t, w, t2, plan)
	jp20DownPaymentCleared(t, w, t2, plan, order)

	jp20LapsedVariant(t, w, other)
	jp20CoverChangedVariant(t, w, other)
	finishMoneyJourney(t, w.a)
}

// jp20DownPaymentRequest is step 6 up to the order: the simulation shows the
// down payment, the plan waits for it and nothing is sent to the ledger.
func jp20DownPaymentRequest(t *testing.T, w *jp20World, tp jp20Taxpayer) paymentsmodule.Plan {
	t.Helper()
	journeyAssertIssue(t, "down payment under the share",
		w.simulate(t, tp, jp20Request(jp20Instalments, jp20Equal, jp20Money(jp20DownPayment/2))),
		"/down_payment", "down_payment_too_small", "")
	sim := journeyDecodeResponse[paymentsmodule.PlanSimulation](t, "simulation with a down payment",
		w.simulate(t, tp, jp20Request(10, jp20Equal, jp20Money(jp20DownPayment))), http.StatusOK)
	if sim.DownPayment != jp20Money(jp20DownPayment) {
		t.Fatalf("simulation down payment = %s, want %s", sim.DownPayment, jp20Money(jp20DownPayment))
	}
	jp20AssertSimulation(t, sim, jp20Arrears-jp20DownPayment, jp20DownTotal)
	return w.requestAndSubmit(t, tp, jp20RequestKey, jp20PlanRequest(jp20Money(jp20DownPayment), true))
}

// jp20PlanOrder reads the one order issued for a plan's down payment.
func jp20PlanOrder(t *testing.T, w *jp20World, tp jp20Taxpayer, plan string) paymentsmodule.PaymentOrder {
	t.Helper()
	path := strings.Replace(paymentsmodule.AccountPaymentOrdersPath, jp20AccountPart, tp.account, 1)
	orders := journeyDecodeResponse[[]paymentsmodule.PaymentOrder](t, "account orders",
		journeyCall(t, w.a, "account orders", http.MethodGet, path, cast.Taxpayer.Token, ""), http.StatusOK)
	for _, order := range orders {
		if order.PlanReference == plan {
			return order
		}
	}
	t.Fatalf("no order for plan %s in %+v", plan, orders)
	return paymentsmodule.PaymentOrder{}
}

// jp20AwaitingDownPayment checks what step 6 leaves: the plan waits for its
// down payment behind exactly one order over the covered liability, the
// ledger has heard nothing and T2's account shows no hold and all the debt.
func jp20AwaitingDownPayment(t *testing.T, w *jp20World, tp jp20Taxpayer,
	plan paymentsmodule.Plan,
) paymentsmodule.PaymentOrder {
	t.Helper()
	if plan.State != paymentsmodule.PlanStateAwaitingDownPayment || !plan.ApprovedBySystem {
		t.Fatalf("plan = %+v, want awaiting_down_payment approved by the system", plan)
	}
	journeyConflict(t, "T reads the plan before the down payment",
		journeyCall(t, w.a, "T reads the plan", http.MethodGet, jp20PlanPath+plan.Reference,
			cast.Taxpayer.Token, ""), "/state", "down_payment_not_cleared")
	order := jp20PlanOrder(t, w, tp, plan.Reference)
	original := plan.CoveredLiabilities[0].LiabilityReference
	if order.Kind != paymentsmodule.PaymentOrderKindComposed ||
		order.State != paymentsmodule.PaymentOrderStateIssued || order.Amount != jp20Money(jp20DownPayment) ||
		len(order.Lines) != 1 || order.Lines[0].LiabilityReference != original ||
		order.Lines[0].Amount != jp20Money(jp20DownPayment) {
		t.Fatalf("down payment order = %+v, want one issued line of %s over %s",
			order, jp20Money(jp20DownPayment), original)
	}
	jp20AssertNothingSent(t, w, tp, plan.Reference)
	return order
}

// jp20AssertNothingSent proves the ledger was not told of a plan: no
// activation instruction, no instalments, no hold and the whole debt open.
func jp20AssertNothingSent(t *testing.T, w *jp20World, tp jp20Taxpayer, plan string) {
	t.Helper()
	if got := w.payments(t, jp20InstructionSQL, jp20InstructionID(plan)); got != 0 {
		t.Fatalf("plan_activated instructions = %d, want none", got)
	}
	facts := w.planFacts(t, tp)
	if facts.ActivePlan != "" || len(facts.Holds) != 0 || len(facts.Liabilities) != 1 ||
		facts.Liabilities[0].Origin == jp20PlanOrigin || w.ledgerBalance(t, tp) != jp20Arrears {
		t.Fatalf("ledger plan facts = %+v, want no plan, no hold and %s open", facts, jp20Money(jp20Arrears))
	}
}

// jp20DownPaymentCleared is step 7: the order is paid, the plan is activated
// for what is left only after the ledger allocated the money, and the ledger
// books the rest into instalments.
func jp20DownPaymentCleared(t *testing.T, w *jp20World, tp jp20Taxpayer,
	plan paymentsmodule.Plan, order paymentsmodule.PaymentOrder,
) {
	t.Helper()
	w.payOrder(t, order.Reference, "JP20-D1", jp20DownPayment)
	sent := func() int64 { return w.payments(t, jp20InstructionSQL, jp20InstructionID(plan.Reference)) }
	for jp20Received(t, w, tp) != jp20DownPayment {
		if sent() != 0 {
			t.Fatal("plan_activated was sent before the ledger allocated the down payment")
		}
		w.a.dispatchPass(t)
	}
	for range 4 {
		if sent() == 1 {
			break
		}
		w.a.dispatchPass(t)
	}
	if w.payments(t, jp20FinancedSQL, jp20InstructionID(plan.Reference), jp20Money(jp20Arrears-jp20DownPayment)) != 1 {
		t.Fatalf("plan_activated for %s not sent once", jp20Money(jp20Arrears-jp20DownPayment))
	}
	w.a.dispatchPass(t)
	w.a.dispatchPass(t)
	active := w.onlyPlan(t, tp)
	if active.State != paymentsmodule.PlanStateActive || len(active.InstalmentLiabilityReferences) != 10 {
		t.Fatalf("plan after plan_booked = %+v, want active", active)
	}
	jp20AssertRebooked(t, w, tp, active, jp20DownTotal)
}

// jp20Received sums the receipts the ledger shows on an account.
func jp20Received(t *testing.T, w *jp20World, tp jp20Taxpayer) int64 {
	t.Helper()
	receipts := journeyDecodeResponse[[]accounting.ReceiptSummary](t, "account receipts",
		journeyCall(t, w.a, "account receipts", http.MethodGet,
			jp20AccountPath+tp.account+"/receipts", cast.LedgerMaker.Token, ""), http.StatusOK)
	var total int64
	for _, receipt := range receipts {
		total += jp20Minor(t, receipt.Amount)
	}
	return total
}

func jp20WithoutDownPayment(t *testing.T) {
	t.Helper()
	w := jp20Start(t, "paymentsjp20plain", "")
	t1 := w.registerT1(t)
	late := w.registerOther(t)
	clk := newFilingClock(t, w.a)
	clk.toDay(epFiledDay)
	fileVATDebt(t, t1.party, jp20ArrearsLabel, jp20Arrears)
	fileVATDebt(t, late.party, "jp20-small", jp20SmallArrears)
	clk.toDay(jp20PlanDay)
	completeFiledPlan(t, w, t1)
	jp20EligibilityRefusals(t, w, late)
	finishMoneyJourney(t, w.a)
}

func completeFiledPlan(t *testing.T, w *jp20World, t1 jp20Taxpayer) {
	t.Helper()
	jp20SimulateStep(t, w, t1)
	plan := jp20ApproveStep(t, w, t1)
	active := jp20ActivateStep(t, w, t1, plan)
	jp20ActiveRefusals(t, w, t1)
	jp20FirstInstalmentStep(t, w, t1, active)
	jp20CompleteStep(t, w, t1, active)
}

// jp20SimulateStep is step 1: the answer is eligible, stores nothing and is
// the same when asked twice.
func jp20SimulateStep(t *testing.T, w *jp20World, tp jp20Taxpayer) {
	t.Helper()
	first := w.simulate(t, tp, jp20Request(10, jp20Equal, jp20NoDown))
	second := w.simulate(t, tp, jp20Request(10, jp20Equal, jp20NoDown))
	sim := journeyDecodeResponse[paymentsmodule.PlanSimulation](t, "simulation", first, http.StatusOK)
	if snapshotBody(first) != snapshotBody(second) {
		t.Fatalf("second simulation differs: %s vs %s", first.Body, second.Body)
	}
	jp20AssertSimulation(t, sim, jp20Arrears, jp20Total)
	if plans := w.plans(t, tp); len(plans) != 0 {
		t.Fatalf("plans after simulating = %+v, want none", plans)
	}
}

// jp20ApproveStep is step 2: the owner requests the plan, accepts the terms
// and the system approves it with no officer acting.
func jp20ApproveStep(t *testing.T, w *jp20World, tp jp20Taxpayer) paymentsmodule.Plan {
	t.Helper()
	req := jp20PlanRequest(jp20NoDown, true)
	plan := w.requestAndSubmit(t, tp, jp20RequestKey, req)
	journeyStatus(t, "T repeats the request", w.request(t, tp, jp20RequestKey, req), http.StatusCreated)
	if got := len(w.plans(t, tp)); got != 1 {
		t.Fatalf("plans after a repeated request = %d, want 1", got)
	}
	jp20AssertSystemApproved(t, w, plan)
	return plan
}

// jp20ActivateStep is step 3: the activation instruction goes out at once and
// the plan is active only after the ledger's answer is delivered.
func jp20ActivateStep(t *testing.T, w *jp20World, tp jp20Taxpayer, plan paymentsmodule.Plan) paymentsmodule.PlanSummary {
	t.Helper()
	if plan.State != paymentsmodule.PlanStateActivating ||
		w.payments(t, jp20InstructionSQL, jp20InstructionID(plan.Reference)) != 1 {
		t.Fatalf("plan %+v, want activating with plan_activated sent at once", plan)
	}
	query := accounting.PlanFactsQuery{Store: w.a.accountingStore, Pack: w.a.pack}
	if held, err := query.PlanInstalments(t.Context(), plan.Reference); err != nil || len(held) != 0 {
		t.Fatalf("ledger instalments before delivery = %+v, %v, want none", held, err)
	}
	w.a.dispatchPass(t)
	if got := w.ledger(t, jp20BookedSQL, plan.Reference); got != 1 {
		t.Fatalf("plan_booked answers = %d, want 1 held back", got)
	}
	if held := w.onlyPlan(t, tp); held.State != paymentsmodule.PlanStateActivating {
		t.Fatalf("plan before the answer is delivered = %+v, want activating", held)
	}
	w.a.dispatchPass(t)
	active := w.onlyPlan(t, tp)
	if active.State != paymentsmodule.PlanStateActive || len(active.InstalmentLiabilityReferences) != 10 {
		t.Fatalf("plan after plan_booked = %+v, want active with ten instalment references", active)
	}
	jp20AssertRebooked(t, w, tp, active, jp20Total)
	jp20ReplayBooked(t, w, tp, active)
	return active
}

func jp20ReplayBooked(t *testing.T, w *jp20World, tp jp20Taxpayer, active paymentsmodule.PlanSummary) {
	t.Helper()
	event := readJSONString(t, w.a.accountingStore, `SELECT event_id FROM accounting.outbox
		WHERE event_type = 'io.civiclevy.accounting.plan_booked' AND subject = $1`, active.Reference)
	before := journeyCount(t, w.a, `SELECT count(*) FROM history_record WHERE target = $1`, active.Reference)
	redeliverOutboxEvent(t, w.a, w.a.accountingStore, "accounting.event_delivery", event)
	drainPaymentsDelivery(t, w.a)
	after := w.onlyPlan(t, tp)
	if after.Revision != active.Revision || after.State != active.State ||
		journeyCount(t, w.a, `SELECT count(*) FROM history_record WHERE target = $1`, active.Reference) != before {
		t.Fatalf("plan after plan_booked twice = %+v, want %+v unchanged", after, active)
	}
}

// jp20AssertRebooked compares the ledger with Payments after activation: the
// covered liability is settled, ten instalment liabilities carry the whole
// schedule and a plan hold stops ordinary collection.
func jp20AssertRebooked(t *testing.T, w *jp20World, tp jp20Taxpayer, plan paymentsmodule.PlanSummary, wantOpen int64) {
	t.Helper()
	items := w.liabilities(t, tp)
	if len(items) != 11 || items[0].Settlement != jp20Settled || items[0].Open != jp20NoDown {
		t.Fatalf("ledger liabilities = %+v, want the original settled and ten instalments", items)
	}
	var open int64
	for i, item := range items[1:] {
		if item.Origin != jp20PlanOrigin || item.OriginReference != plan.Reference ||
			item.LiabilityReference != plan.InstalmentLiabilityReferences[i] {
			t.Fatalf("instalment liability %d = %+v, want plan %s reference %s",
				i+1, item, plan.Reference, plan.InstalmentLiabilityReferences[i])
		}
		open += jp20Minor(t, item.Open)
	}
	if got := w.ledgerBalance(t, tp); open != wantOpen || got != wantOpen {
		t.Fatalf("ledger open = %d, balance = %d, want %d", open, got, wantOpen)
	}
	facts := w.planFacts(t, tp)
	if facts.ActivePlan != plan.Reference || len(facts.Holds) != 1 ||
		facts.Holds[0].Kind != jp20PlanOrigin || !facts.Holds[0].StopsCollection {
		t.Fatalf("ledger plan facts = %+v, want the active plan and one plan hold", facts)
	}
}

// jp20FirstInstalmentStep is step 4.
func jp20FirstInstalmentStep(t *testing.T, w *jp20World, tp jp20Taxpayer, plan paymentsmodule.PlanSummary) {
	t.Helper()
	w.payPlan(t, plan.Reference, "JP20-E1", jp20FirstPayment)
	paymentFamilyDrain(t, w.a)
	paid := w.onlyPlan(t, tp)
	if paid.State != paymentsmodule.PlanStateActive || paid.Settled != jp20Money(jp20FirstPayment) ||
		paid.Schedule[0].State != jp20Settled || paid.Schedule[1].State != "open" ||
		paid.NextDueDay != plan.Schedule[1].DueDate {
		t.Fatalf("plan after the first instalment = %+v, want it settled and the next due day %s",
			paid, plan.Schedule[1].DueDate)
	}
	jp20AssertSettled(t, w, tp, paid, jp20Total-jp20FirstPayment)
}

// jp20AssertSettled reads the ledger's own view of the plan's liabilities and
// compares its cleared and open totals with what Payments shows, to the cent.
func jp20AssertSettled(t *testing.T, w *jp20World, tp jp20Taxpayer, plan paymentsmodule.PlanSummary, wantOpen int64) {
	t.Helper()
	var cleared, open int64
	for _, item := range w.liabilities(t, tp) {
		if item.Origin == jp20PlanOrigin && item.OriginReference == plan.Reference {
			cleared += jp20Minor(t, item.Cleared)
			open += jp20Minor(t, item.Open)
		}
	}
	if jp20Money(cleared) != plan.Settled || open != wantOpen || w.ledgerBalance(t, tp) != wantOpen {
		t.Fatalf("ledger cleared %d open %d balance %d, plan shows settled %s, want open %d",
			cleared, open, w.ledgerBalance(t, tp), plan.Settled, wantOpen)
	}
}

// jp20CompleteStep is step 5: the rest is paid, the last instalment completes
// the plan, plan_completed is published once and the hold is gone.
func jp20CompleteStep(t *testing.T, w *jp20World, tp jp20Taxpayer, plan paymentsmodule.PlanSummary) {
	t.Helper()
	w.payPlan(t, plan.Reference, "JP20-E2", jp20RestPayment)
	paymentFamilyDrain(t, w.a)
	done := w.onlyPlan(t, tp)
	if done.State != paymentsmodule.PlanStateCompleted || done.Settled != jp20Money(jp20Total) || done.NextDueDay != "" {
		t.Fatalf("plan after the last instalment = %+v, want completed and fully settled", done)
	}
	for _, item := range done.Schedule {
		if item.State != jp20Settled {
			t.Fatalf("instalment %+v, want settled", item)
		}
	}
	if got := w.payments(t, jp20PublishedSQL, paymentsmodule.PlanCompletedType, plan.Reference); got != 1 {
		t.Fatalf("plan_completed events = %d, want 1", got)
	}
	jp20AssertSettled(t, w, tp, done, 0)
	facts := w.planFacts(t, tp)
	if facts.ActivePlan != "" || len(facts.Holds) != 0 || len(facts.Liabilities) != 0 {
		t.Fatalf("ledger plan facts after completion = %+v, want no plan and no hold", facts)
	}
}

// jp20AssertSimulation checks an equal principal schedule at one percent a
// month over ten instalments: each capital is a tenth of the principal and
// interest falls from one percent of the principal to one percent of the last
// capital.
func jp20AssertSimulation(t *testing.T, sim paymentsmodule.PlanSimulation, principal, total int64) {
	t.Helper()
	if !sim.Eligible || len(sim.Schedule) != 10 {
		t.Fatalf("simulation = %+v, want eligible with 10 instalments", sim)
	}
	var capital, interest int64
	for _, item := range sim.Schedule {
		if jp20Minor(t, item.Capital) != principal/10 {
			t.Fatalf("instalment %+v, want capital %s", item, jp20Money(principal/10))
		}
		capital += jp20Minor(t, item.Capital)
		interest += jp20Minor(t, item.Interest)
	}
	if jp20Minor(t, sim.Schedule[0].Interest) != principal/100 ||
		jp20Minor(t, sim.Schedule[9].Interest) != principal/1000 ||
		capital != principal || capital+interest != total {
		t.Fatalf("schedule = %+v, want capital %s, interest %s down to %s, total %s", sim.Schedule,
			jp20Money(principal), jp20Money(principal/100), jp20Money(principal/1000), jp20Money(total))
	}
}

func jp20AssertSystemApproved(t *testing.T, w *jp20World, plan paymentsmodule.Plan) {
	t.Helper()
	if !plan.ApprovedBySystem || plan.DecidedBy != "" {
		t.Fatalf("submitted plan = %+v, want approved by the system with no officer", plan)
	}
	if got := w.payments(t, jp20ScheduleSQL, paymentsmodule.PlanApprovedType, plan.Reference, 10); got != 1 {
		t.Fatalf("plan_approved events carrying the schedule = %d, want 1", got)
	}
	if got := journeyCount(t, w.a, `SELECT count(*) FROM history_record
		WHERE target_kind = 'plan' AND target = $1 AND actor <> $2`, plan.Reference, string(plan.Maker)); got != 0 {
		t.Fatalf("plan history rows by anyone but the owner = %d, want 0", got)
	}
	if got := journeyCount(t, w.a, `SELECT count(*) FROM history_record
		WHERE target_kind = 'plan' AND target = $1 AND action = 'plan_approved' AND next_state = 'approved'`,
		plan.Reference); got != 1 {
		t.Fatalf("plan approved history rows = %d, want 1", got)
	}
}

// jp20ActiveRefusals refuses what the plan policy forbids: a term past the
// track, a method the pack does not allow, terms left unaccepted and a second
// plan while one is active.
func jp20ActiveRefusals(t *testing.T, w *jp20World, tp jp20Taxpayer) {
	t.Helper()
	journeyAssertIssue(t, "30 instalments", w.simulate(t, tp, jp20Request(30, jp20Equal, jp20NoDown)),
		"/instalments", "term_too_long", "")
	journeyAssertIssue(t, "unknown method", w.simulate(t, tp, jp20Request(10, "balloon", jp20NoDown)),
		"/method", "method_not_allowed", "")
	journeyAssertIssue(t, "terms not accepted",
		w.request(t, tp, "", jp20PlanRequest(jp20NoDown, false)),
		"/accepted_terms", "terms_not_accepted", "")
	journeyConflict(t, "second plan while one is active",
		w.request(t, tp, "", jp20PlanRequest(jp20NoDown, true)),
		"/active_plan", "plan_already_active")
}

// jp20EligibilityRefusals refuses a taxpayer whose arrears are under the
// plan floor and one with a return outstanding.
func jp20EligibilityRefusals(t *testing.T, w *jp20World, late jp20Taxpayer) {
	t.Helper()
	journeyConflict(t, "arrears of 800.00",
		w.simulate(t, late, jp20Request(10, jp20Equal, jp20NoDown)), "/arrears", "arrears_below_plan_floor")

	clk := newFilingClock(t, w.a)
	clk.toDay("2027-02-05")
	fileVATDebt(t, late.party, "jp20-late", jp20Arrears)
	clk.toDay("2027-03-05")
	obligation := filingOpenObligation(t, w.a, cast.Taxpayer.Token, late.party.vat.reference)
	clk.atLocal(obligation.EffectiveDueDate, "09:00:00")
	refused := w.simulate(t, late, jp20Request(10, jp20Equal, jp20NoDown))
	journeyConflict(t, "an outstanding return", refused, "/returns", "returns_outstanding")
	if !strings.Contains(string(refused.Body), obligation.Reference) {
		t.Fatalf("returns_outstanding = %s, want it to name obligation %s", refused.Body, obligation.Reference)
	}
}

// jp20LapsedVariant lets a down payment order run out unpaid: the order
// expiry job lapses the plan and the ledger never hears of it.
func jp20LapsedVariant(t *testing.T, w *jp20World, tp jp20Taxpayer) {
	t.Helper()
	plan := w.requestAndSubmit(t, tp, "jp20-lapse-request",
		jp20PlanRequest(jp20Money(jp20DownPayment), true))
	order := jp20PlanOrder(t, w, tp, plan.Reference)
	w.a.clock.Set(w.a.clock.Now().AddDate(0, 0, jp20ExpiryDays))
	for _, run := range []string{"jp20-expiry-first", "jp20-expiry-second"} {
		job := paymentsmodule.OrderExpiry{Store: w.a.services.PaymentsStore, Pack: w.a.pack, Clock: w.a.clock}
		if err := job.RunDaily(t.Context(), run); err != nil {
			t.Fatalf("run order expiry %s: %v", run, err)
		}
	}
	lapsed := w.onlyPlan(t, tp)
	if lapsed.State != paymentsmodule.PlanStateLapsed ||
		jp20PlanOrder(t, w, tp, plan.Reference).State != paymentsmodule.PaymentOrderStateExpired {
		t.Fatalf("plan = %+v after its order %s expired, want lapsed", lapsed, order.Reference)
	}
	if got := journeyCount(t, w.a, `SELECT count(*) FROM history_record
		WHERE target_kind = 'plan' AND target = $1 AND action = 'plan_lapsed'`, plan.Reference); got != 1 {
		t.Fatalf("plan lapsed history rows = %d, want 1", got)
	}
	jp20AssertNothingSent(t, w, tp, plan.Reference)
}

// jp20CoverChangedVariant changes the covered liability with another posting
// before the down payment lands: the ledger refuses the activation with
// plan_cover_changed, the plan goes back to a draft and the down payment
// stays applied to the debt.
func jp20CoverChangedVariant(t *testing.T, w *jp20World, tp jp20Taxpayer) {
	t.Helper()
	plan := w.requestAndSubmit(t, tp, "jp20-cover-request",
		jp20PlanRequest(jp20Money(jp20DownPayment), true))
	order := jp20PlanOrder(t, w, tp, plan.Reference)
	original := plan.CoveredLiabilities[0].LiabilityReference
	jp20OtherPayment(t, w, original)
	w.payOrder(t, order.Reference, "JP20-D2", jp20DownPayment)
	paymentFamilyDrain(t, w.a)
	var refused paymentsmodule.PlanSummary
	for _, item := range w.plans(t, tp) {
		if item.Reference == plan.Reference {
			refused = item
		}
	}
	if refused.State != paymentsmodule.PlanStateDraft || refused.RefusalReason != "plan_cover_changed" {
		t.Fatalf("plan = %+v, want a draft refused with plan_cover_changed", refused)
	}
	paid := int64(jp20OtherPaid + jp20DownPayment)
	var open int64
	for _, item := range w.liabilities(t, tp) {
		if item.Origin == jp20PlanOrigin {
			t.Fatalf("ledger liability %+v, want no instalment liability", item)
		}
		open += jp20Minor(t, item.Open)
	}
	if got := jp20Received(t, w, tp); got != paid || open != jp20Arrears-paid ||
		w.ledgerBalance(t, tp) != jp20Arrears-paid {
		t.Fatalf("ledger received %d open %d, want %d received and %d open", got, open, paid, jp20Arrears-paid)
	}
	if facts := w.planFacts(t, tp); facts.ActivePlan != "" || len(facts.Holds) != 0 {
		t.Fatalf("ledger plan facts = %+v, want no plan and no hold", facts)
	}
}

// jp20OtherPayment is another posting on the covered liability: a payment
// that names the liability itself.
func jp20OtherPayment(t *testing.T, w *jp20World, liability string) {
	t.Helper()
	order := paymentFamilyOrder(t, w.a, liability)
	w.payOrder(t, order, "JP20-OTHER", jp20OtherPaid)
	paymentFamilyDrain(t, w.a)
}
