package e2e

import (
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	simulatedpayments "github.com/mtjikuzu/civiclevy/internal/simulated/payments"
)

const (
	planCutoverReference   = "plan-family-cutover"
	planCutoverLiability   = 100000
	planCutoverDueDay      = "2027-01-20"
	planCutoverPaymentRef  = "PAY-PLAN-CUTOVER"
	planCutoverSwitchPath  = "/api/v1/payment-sender-families/plan"
	planCutoverPlanPath    = "/api/v1/plans/" + planCutoverReference
	planCutoverPlansSuffix = "/plans"
)

func TestPlanFamilyTakeoverAdoptsPlanAndCompletesOnce(t *testing.T) {
	t.Parallel()
	a := startSimulatedPayments(t, "planfamilycutover", nil)
	party := a1sRegisterIndividual(t, a)
	a.dispatchPass(t)
	a1sApplyHandoff(t, a, party.vat.firstPosting("plan-cutover", planCutoverLiability, planCutoverDueDay))
	account := party.vat.accountRef()
	amount := bankFileAmount(a.pack, planCutoverLiability)
	liability := readJSONString(t, a.accountingStore, `SELECT liability_reference FROM liability
		WHERE origin='return' AND account_id = (
			SELECT id FROM taxpayer_account WHERE account_reference=$1
		) ORDER BY id DESC LIMIT 1`, account)
	sendPaymentsMessage(t, a, "plan-cutover-activate", paymentMessage("plan_activated", map[string]any{
		"plan_reference":    planCutoverReference,
		"account_reference": account,
		"covered_liabilities": []any{map[string]any{
			"liability_reference": liability, "amount": amount,
		}},
		"instalments": []any{map[string]any{
			"number": 1, "due_date": "2027-01-01", "capital": amount, "interest": "0.00",
		}},
	}))
	a.dispatchPass(t)
	a.dispatchPass(t)

	family := journeyDecodeResponse[paymentsmodule.SenderFamily](t, "plan family takeover",
		journeyCall(t, a, "plan family takeover", http.MethodPost,
			planCutoverSwitchPath+"/takeover", cast.PaymentsOfficer.Token, ""), http.StatusOK)
	if family.Family != "plan" || family.State != paymentsmodule.SenderFamilyStateReal {
		t.Fatalf("plan family takeover = %+v, want real", family)
	}
	adoption := journeyDecodeResponse[paymentsmodule.SenderFamilyAdoption](t, "plan adoption",
		journeyCall(t, a, "plan adoption", http.MethodPost, planCutoverSwitchPath+"/adoptions",
			cast.PaymentsOfficer.Token, `{"reference":"`+planCutoverReference+`"}`),
		http.StatusCreated)
	if adoption.Family != "plan" || adoption.Reference != planCutoverReference {
		t.Fatalf("plan adoption = %+v", adoption)
	}
	assertAdoptedPlanList(t, a, party.taxpayerRef, amount)
	payLastPlanInstalment(t, a, party, amount)
	a.dispatchPass(t)
	a.dispatchPass(t)
	a.dispatchPass(t)
	completed := journeyDecodeResponse[paymentsmodule.Plan](t, "read completed plan",
		journeyCall(t, a, "read completed plan", http.MethodGet, planCutoverPlanPath,
			cast.PaymentsOfficer.Token, ""), http.StatusOK)
	if completed.State != paymentsmodule.PlanStateCompleted || len(completed.Schedule) != 1 {
		t.Fatalf("completed plan = %+v, want completed with its whole schedule", completed)
	}
	if count := readJSONCount(t, a.accountingStore, `SELECT count(*) FROM outbox
		WHERE event_type='io.civiclevy.accounting.plan_settled' AND subject=$1`,
		planCutoverReference); count != 1 {
		t.Fatalf("ledger plan_settled count = %d, want 1", count)
	}
	instalments, err := (accounting.PlanFactsQuery{Store: a.accountingStore, Pack: a.pack}).
		PlanInstalments(t.Context(), planCutoverReference)
	if err != nil || len(instalments) != 1 || instalments[0].State != accounting.PlanInstalmentSettled {
		t.Fatalf("ledger plan instalments = %+v, %v", instalments, err)
	}
	assertSimulatedPlanTerminatedRefused(t, a)
}

func assertAdoptedPlanList(t *testing.T, a *app, taxpayer, amount string) {
	t.Helper()
	booked, err := (accounting.PlanFactsQuery{Store: a.accountingStore, Pack: a.pack}).
		PlanInstalments(t.Context(), planCutoverReference)
	if err != nil || len(booked) != 1 || booked[0].LiabilityReference == "" {
		t.Fatalf("ledger plan instalments before adoption = %+v, %v", booked, err)
	}
	plans := journeyDecodeResponse[[]paymentsmodule.PlanSummary](t, "list adopted plan",
		journeyCall(t, a, "list adopted plan", http.MethodGet,
			"/api/v1/taxpayers/"+taxpayer+planCutoverPlansSuffix, cast.PaymentsOfficer.Token, ""),
		http.StatusOK)
	if len(plans) != 1 {
		t.Fatalf("adopted plans = %+v, want one", plans)
	}
	plan := plans[0]
	if plan.Reference != planCutoverReference || plan.State != paymentsmodule.PlanStateActive ||
		len(plan.Schedule) != 1 || plan.Schedule[0].LiabilityReference != booked[0].LiabilityReference ||
		plan.Schedule[0].State != "open" || plan.Schedule[0].Capital != amount {
		t.Fatalf("adopted plan summary = %+v, want active with ledger schedule", plan)
	}
}

func payLastPlanInstalment(t *testing.T, a *app, party *a1sParty, amount string) {
	t.Helper()
	sendPaymentsMessage(t, a, "plan-cutover-last-instalment", paymentMessage("payment_cleared", map[string]any{
		"payment_reference": planCutoverPaymentRef,
		"amount":            amount,
		"currency":          a.pack.Currency,
		"value_date":        a.clock.Now().UTC().Format(time.DateOnly),
		"channel":           "bank_transfer",
		"bank_account":      "collections",
		"target": map[string]any{
			"registration_reference": party.vat.reference,
			"tax_type":               "vat",
			"plan_reference":         planCutoverReference,
		},
	}))
}

func assertSimulatedPlanTerminatedRefused(t *testing.T, a *app) {
	t.Helper()
	resp, err := a.do(t.Context(), http.MethodPost, simulatedpayments.Path,
		testTokenService, `{"message":"`+paymentsmodule.PlanTerminatedAction+`","plan_reference":"`+
			planCutoverReference+`"}`, "plan-terminated-after-switch")
	if err != nil {
		t.Fatalf("simulated plan_terminated: %v", err)
	}
	problem := journeyProblemResponse(t, "simulated plan_terminated after switch", resp, http.StatusForbidden)
	if len(problem.Errors) != 1 || problem.Errors[0].Reason != "family_switched" ||
		problem.Errors[0].Pointer != "/family" {
		t.Fatalf("simulated plan_terminated problem = %+v", problem)
	}
	if count := readJSONCount(t, a.services.PaymentsStore, `SELECT count(*) FROM payments.outbox
		WHERE subject=$1 AND event_type=$2`,
		planCutoverReference, paymentcontract.TypePrefix+paymentsmodule.PlanTerminatedAction); count != 0 {
		t.Fatalf("refused plan_terminated appended %d events", count)
	}
}
