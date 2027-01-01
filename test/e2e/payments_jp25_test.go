package e2e

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	jp25Label        = "paymentsjp25"
	jp25KindOrg      = "organisation"
	jp25KindPerson   = "individual"
	jp25PayoutPrefix = "PAYOUT00000"
	jp25ClaimOne     = "1000.00"
	jp25ClaimTwo     = "800.00"
	jp25ClaimThree   = "600.00"
	jp25ClaimOpen    = "500.00"
	jp25ClaimWaiting = "300.00"
)

type jp25Taxpayer struct {
	token    string
	party    *a1sParty
	payout   string
	taxpayer string
}

type jp25Journey struct {
	t        *testing.T
	a        *app
	t1       jp25Taxpayer
	t2       jp25Taxpayer
	t3       jp25Taxpayer
	income   *a1sRegistration
	claims   map[string]string
	statusID int
}

func TestJP25ReportsReconcileToTheirRows(t *testing.T) {
	t.Parallel()
	j := &jp25Journey{t: t, a: startPaymentsApp(t, jp25Label, nil), claims: map[string]string{}}
	j.registerCast()
	j.paidClaims()
	j.openClaim()
	j.plans()
	j.clearTransfers()
	ledger := j.closeTheDay()
	j.assertTurnaround()
	j.assertArrears(ledger)
	before := j.snapshotBodies(jp25DayOne)
	j.addAfterTheDay()
	j.assertUnchanged(before, ledger)
	j.assertReplay(before)
	j.assertLaterSnapshots()
	j.assertRefusals()
	j.refuseSecondClaim()
	j.assertHealth()
	j.ledgerAgrees()
}

// at moves the injected clock to noon of the given day.
func (j *jp25Journey) at(day string) {
	j.t.Helper()
	j.clockAt(day + "T12:00:00Z")
}

// clockAt moves the injected clock to one instant.
func (j *jp25Journey) clockAt(instant string) {
	j.t.Helper()
	parsed, err := time.Parse(time.RFC3339, instant)
	if err != nil {
		j.t.Fatalf("parse instant %s: %v", instant, err)
	}
	j.a.clock.Set(parsed)
}

func (j *jp25Journey) register(token, kind string, withIncome bool) jp25Taxpayer {
	j.t.Helper()
	setup := registrationSetup{Kind: kind, Applicant: token}
	if kind == jp25KindPerson {
		setup.Profile = jp13IndividualProfile(token)
	}
	fx := jp13RegisteredWithVAT(j.t, j.a, setup, jp13Suffix(token) == "3")
	drainPaymentsDelivery(j.t, j.a)
	party := a1sNewParty(j.t, j.a, fx, token)
	if withIncome {
		j.income = a1sActivateType(party, a1sIncomeTax, "income_annual")
		drainPaymentsDelivery(j.t, j.a)
	}
	recordClosurePayoutBy(j.t, j.a, party.taxpayerRef, jp25PayoutPrefix+jp13Suffix(token),
		paymentsmodule.PayoutAccountStateVerified, token)
	return jp25Taxpayer{
		token: token, party: party, taxpayer: party.taxpayerRef,
		payout: jp13VerifiedPayout(j.t, j.a, party.taxpayerRef, token),
	}
}

func (j *jp25Journey) registerCast() {
	j.t.Helper()
	j.t1 = j.register(testTokenApplicant1, jp25KindOrg, true)
	j.t2 = j.register(testTokenApplicant2, jp25KindPerson, false)
	j.t3 = j.register(testTokenApplicant3, jp25KindPerson, false)
}

// credit clears a bank transfer into one VAT account so a refund can be claimed.
func (j *jp25Journey) credit(who jp25Taxpayer, label, amount string) {
	j.t.Helper()
	sendPaymentsMessage(j.t, j.a, "jp25-credit-"+label, paymentMessage("payment_cleared", map[string]any{
		"payment_reference": "PAY-JP25-" + label, "amount": amount, "currency": j.a.pack.Currency,
		"value_date": j.a.clock.Now().UTC().Format(time.DateOnly),
		"channel":    jp25Channel, "bank_account": bankFileAccount,
		"target": map[string]any{
			"registration_reference": who.party.vat.reference, "tax_type": jp13VAT,
		},
	}))
	drainPaymentsDelivery(j.t, j.a)
}

// claim credits the account and opens a refund claim that waits for funding.
func (j *jp25Journey) claim(name string, who jp25Taxpayer, amount string) {
	j.t.Helper()
	j.credit(who, name, amount)
	j.claims[name] = jp13ApproveClaim(j.t, j.a, who.party.vat.accountRef(), who.payout, amount,
		who.token, "jp25-claim-"+name)
}

// pay funds the claims, releases one batch for them and loads the bank's
// answer that settles every instruction.
func (j *jp25Journey) pay(total string, names ...string) {
	j.t.Helper()
	refs := make([]string, 0, len(names))
	lines := make([]paymentFileLine, 0, len(names))
	day := j.a.clock.Now().UTC().Format(time.DateOnly)
	for _, name := range names {
		refs = append(refs, j.claims[name])
		claim := jp13ReadClaim(j.t, j.a, j.claims[name])
		money, err := j.a.pack.Money(claim.NetResidual)
		if err != nil {
			j.t.Fatalf("parse residual %s: %v", claim.NetResidual, err)
		}
		lines = append(lines, paymentFileLine{
			Reference: j.claims[name], AmountMinor: money.MinorUnits(),
			Status: jp13StatusSettled, ValueOn: day,
		})
	}
	batch := jp13ReleaseClaims(j.t, j.a, refs, total)
	j.statusID++
	f := &jp13Fixture{a: j.a, batch: batch}
	jp13LoadStatus(j.t, f, fmt.Sprintf("STATUS-JP25-%d", j.statusID),
		j.a.clock.Now().UTC().Format("2006-01-02T15:04:05Z"), lines)
	drainPaymentsDelivery(j.t, j.a)
	for _, name := range names {
		jp13AssertClaimState(j.t, f, j.claims[name], paymentsmodule.RefundClaimStatePaid)
	}
}

func (j *jp25Journey) paidClaims() {
	j.t.Helper()
	j.at("2026-12-16")
	j.claim("c1", j.t2, jp25ClaimOne)
	j.claim("c2", j.t3, jp25ClaimTwo)
	j.at("2026-12-18")
	j.pay("1800.00", "c1", "c2")
	j.at("2026-12-20")
	j.claim("c3", j.t2, jp25ClaimThree)
	j.at("2026-12-22")
	j.pay(jp25ClaimThree, "c3")
}

func (j *jp25Journey) openClaim() {
	j.t.Helper()
	j.at("2026-12-27")
	j.claim("c4", j.t1, jp25ClaimOpen)
}

const (
	jp25PlanSwitchPath = "/api/v1/payment-sender-families/plan"
	jp25PlanDone       = "jp25-plan-done"
	jp25PlanEnded      = "jp25-plan-ended"
	jp25PlanDoneAmount = "900.00"
	jp25PlanEndAmount  = "600.00"
	jp25Supervisor     = "supervisor-a"
)

// liability posts one assessed liability to an account and returns its reference.
func (j *jp25Journey) liability(reg *a1sRegistration, label string, minor int64, due string) string {
	j.t.Helper()
	payload := reg.firstPosting(label, minor, due)
	payload["return_type"] = label
	a1sApplyHandoff(j.t, j.a, payload)
	drainPaymentsDelivery(j.t, j.a)
	return readJSONString(j.t, j.a.accountingStore, `SELECT liability_reference FROM liability
		WHERE origin='return' AND account_id = (
			SELECT id FROM taxpayer_account WHERE account_reference=$1
		) ORDER BY id DESC LIMIT 1`, reg.accountRef())
}

// activatePlan has the plan engine activate a one instalment plan over one
// liability, as the engine did before Payments took the plan family over.
func (j *jp25Journey) activatePlan(reference string, reg *a1sRegistration, liability, amount, due string) {
	j.t.Helper()
	sendPaymentsMessage(j.t, j.a, reference+"-activate", paymentMessage("plan_activated", map[string]any{
		"plan_reference": reference, "account_reference": reg.accountRef(),
		"covered_liabilities": []any{map[string]any{"liability_reference": liability, "amount": amount}},
		"instalments": []any{map[string]any{
			"number": 1, "due_date": due, "capital": amount, "interest": "0.00",
		}},
	}))
	drainPaymentsDelivery(j.t, j.a)
}

func (j *jp25Journey) plans() {
	j.t.Helper()
	j.at("2027-01-04")
	done := j.liability(j.t2.party.vat, "jp25-plan-done", 90000, "2027-01-10")
	ended := j.liability(j.t3.party.vat, "jp25-plan-ended", 60000, "2027-01-08")
	j.activatePlan(jp25PlanDone, j.t2.party.vat, done, jp25PlanDoneAmount, "2027-01-15")
	j.activatePlan(jp25PlanEnded, j.t3.party.vat, ended, jp25PlanEndAmount, "2027-01-15")
	family := journeyDecodeResponse[paymentsmodule.SenderFamily](j.t, "plan family takeover",
		journeyCall(j.t, j.a, "plan family takeover", http.MethodPost, jp25PlanSwitchPath+"/takeover",
			cast.PaymentsOfficer.Token, ""), http.StatusOK)
	requireJourneyEqual(j.t, "plan family state", family.State, paymentsmodule.SenderFamilyStateReal)
	for _, reference := range []string{jp25PlanDone, jp25PlanEnded} {
		resp := journeyCall(j.t, j.a, "adopt plan", http.MethodPost, jp25PlanSwitchPath+"/adoptions",
			cast.PaymentsOfficer.Token, `{"reference":"`+reference+`"}`)
		journeyStatus(j.t, "adopt plan", resp, http.StatusCreated)
	}
	drainPaymentsDelivery(j.t, j.a)
	j.at("2027-01-12")
	j.completePlan()
	j.at("2027-01-16")
	j.terminatePlan()
}

// completePlan pays the last instalment of the first plan.
func (j *jp25Journey) completePlan() {
	j.t.Helper()
	sendPaymentsMessage(j.t, j.a, "jp25-plan-payment", paymentMessage("payment_cleared", map[string]any{
		"payment_reference": "PAY-JP25-PLAN", "amount": jp25PlanDoneAmount, "currency": j.a.pack.Currency,
		"value_date": j.a.clock.Now().UTC().Format(time.DateOnly),
		"channel":    jp25Channel, "bank_account": bankFileAccount,
		"target": map[string]any{
			"registration_reference": j.t2.party.vat.reference, "tax_type": jp13VAT,
			"plan_reference": jp25PlanDone,
		},
	}))
	drainPaymentsDelivery(j.t, j.a)
	j.requirePlan(jp25PlanDone, paymentsmodule.PlanStateCompleted)
}

func (j *jp25Journey) requirePlan(reference, state string) paymentsmodule.Plan {
	j.t.Helper()
	plan := journeyDecodeResponse[paymentsmodule.Plan](j.t, "read plan",
		journeyCall(j.t, j.a, "read plan", http.MethodGet, "/api/v1/plans/"+reference,
			cast.PaymentsOfficer.Token, ""), http.StatusOK)
	requireJourneyEqual(j.t, "plan "+reference, plan.State, state)
	return plan
}

func (j *jp25Journey) decideTermination(termination, token string) httpResult {
	j.t.Helper()
	return journeyStepRequest(j.t, j.a, "decide plan termination", http.MethodPost,
		"/api/v1/plan-terminations/"+termination+"/decision", token,
		map[string]any{"decision": paymentsmodule.PlanDecisionApprove})
}

// terminatePlan ends the second plan: a payments officer proposes, the same
// officer is refused as the approver, then the supervisor and the
// commissioner approve in turn.
func (j *jp25Journey) terminatePlan() {
	j.t.Helper()
	proposed := journeyDecodeResponse[paymentsmodule.PlanTermination](j.t, "propose termination",
		journeyStepRequest(j.t, j.a, "propose termination", http.MethodPost,
			"/api/v1/plans/"+jp25PlanEnded+"/terminations", cast.PaymentsOfficer.Token,
			map[string]any{"reason": "Instalment not kept."}), http.StatusCreated)
	self := j.decideTermination(proposed.Reference, cast.PaymentsOfficer.Token)
	problem := journeyProblemResponse(j.t, "maker decides termination", self, http.StatusForbidden)
	requireJourneyEqual(j.t, "maker refusal reason", problem.Errors[0].Reason, "maker_is_approver")
	requireJourneyEqual(j.t, "maker refusal pointer", problem.Errors[0].Pointer, "/maker")
	for _, token := range []string{jp25Supervisor, cast.Commissioner.Token} {
		journeyStatus(j.t, "approve termination", j.decideTermination(proposed.Reference, token), http.StatusOK)
	}
	drainPaymentsDelivery(j.t, j.a)
	j.requirePlan(jp25PlanEnded, paymentsmodule.PlanStateTerminated)
}

const (
	jp25DayOne      = "2027-01-31"
	jp25DayTwo      = "2027-02-05"
	jp25ReportsPath = "/api/v1/payment-reports/"
)

// liabilities posts one liability for each transfer and returns the issued
// payment orders in the order of the amounts.
func (j *jp25Journey) orders(amounts ...string) []paymentsmodule.PaymentOrder {
	j.t.Helper()
	for index, amount := range amounts {
		money, err := j.a.pack.Money(amount)
		if err != nil {
			j.t.Fatalf("parse order amount %s: %v", amount, err)
		}
		j.liability(j.income, fmt.Sprintf("jp25-order-%s-%d", j.a.clock.Now().Format(time.DateOnly), index),
			money.MinorUnits(), "2027-01-20")
	}
	drainPaymentsDelivery(j.t, j.a)
	path := strings.Replace(paymentsmodule.AccountPaymentOrdersPath, "{account}", j.income.accountRef(), 1)
	listed := journeyDecodeResponse[[]paymentsmodule.PaymentOrder](j.t, "account payment orders",
		journeyCall(j.t, j.a, "account payment orders", http.MethodGet, path, cast.PaymentsOfficer.Token, ""),
		http.StatusOK)
	byAmount := map[string]paymentsmodule.PaymentOrder{}
	for _, order := range listed {
		if order.State == paymentsmodule.PaymentOrderStateIssued {
			byAmount[order.Amount] = order
		}
	}
	out := make([]paymentsmodule.PaymentOrder, 0, len(amounts))
	for _, amount := range amounts {
		if byAmount[amount].Reference == "" {
			j.t.Fatalf("no issued order of %s in %+v", amount, listed)
		}
		out = append(out, byAmount[amount])
	}
	return out
}

// transfers loads one bank statement that pays each order and lets the bank
// line matching job clear the payments.
func (j *jp25Journey) transfers(sequence int, opening string, orders []paymentsmodule.PaymentOrder) string {
	j.t.Helper()
	day := j.a.clock.Now().UTC().Format(time.DateOnly)
	var body strings.Builder
	total := int64(0)
	for index, order := range orders {
		money, err := j.a.pack.Money(order.Amount)
		if err != nil {
			j.t.Fatalf("parse order amount %s: %v", order.Amount, err)
		}
		total += money.MinorUnits()
		fmt.Fprintf(&body, "JP25E%d%02d,%s,%s,Bank transfer,%s\n", sequence, index, day, order.Amount, order.Reference)
	}
	closing := bankFileAmount(j.a.pack, jp25Minor(j.t, j.a, opening)+total)
	csv := fmt.Sprintf("sequence_no,statement_on,opening_balance,closing_balance\n%d,%s,%s,%s\n"+
		"entry_reference,value_on,amount,reference_text,reference\n%s", sequence, day, opening, closing, body.String())
	loadBankFile(j.t, j.a, cast.TreasuryOfficer.Token, bankFileAccount, []byte(csv))
	drainPaymentsDelivery(j.t, j.a)
	if err := j.a.services.PaymentsJobs.RunEvent(j.t.Context(),
		paymentsmodule.BankStatementLoadedEventType, j.a.clock.Now()); err != nil {
		j.t.Fatalf("run statement matching: %v", err)
	}
	drainPaymentsDelivery(j.t, j.a)
	return closing
}

func jp25Minor(t *testing.T, a *app, amount string) int64 {
	t.Helper()
	money, err := a.pack.Money(amount)
	if err != nil {
		t.Fatalf("parse amount %s: %v", amount, err)
	}
	return money.MinorUnits()
}
