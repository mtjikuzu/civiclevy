package e2e

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	simulatedpayments "github.com/mtjikuzu/civiclevy/internal/simulated/payments"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

const (
	jp32PlanReference = "jp32-plan"
	jp32Liability     = 100000
	jp32DueDay        = "2027-01-20"
	jp32LastPayment   = "PAY-JP32-LAST"
	jp32PlanPath      = paymentsmodule.SenderFamiliesPath + "/plan"
	jp32ActivateKey   = "jp32-plan-activated"
	jp32ChangedAmount = "2.00"
	jp32Conflict      = "instruction_reference_conflict"
)

// TestJP32TakePlanAndTouristFamiliesOver proves the module adopts and
// completes a plan the simulated sender activated, that the tourist family is
// switched only after the ledger has refused a changed payout, and that the
// simulated sender is silent once every family is real.
func TestJP32TakePlanAndTouristFamiliesOver(t *testing.T) {
	t.Parallel()
	a := startSimulatedPayments(t, "paymentsjp32", nil)
	party := a1sRegisterIndividual(t, a)
	a.dispatchPass(t)
	a1sApplyHandoff(t, a, party.vat.firstPosting("jp32-posting", jp32Liability, jp32DueDay))
	amount := bankFileAmount(a.pack, jp32Liability)

	claim := jp32SimulatedSenderWork(t, a, party, amount)
	paymentFamilyBackfill(t, a)
	paymentFamilyTakeover(t, a)
	touristCutoverTakeover(t, a, paymentcontract.FamilyRefund)

	jp32AssertFamiliesInFlight(t, a)
	jp32AssertAlreadyRealRefused(t, a)
	jp32TakePlanOver(t, a)
	jp32AdoptPlan(t, a, party.taxpayerRef, amount)
	jp32PayLastInstalment(t, a, amount)
	jp32AssertCompleted(t, a)
	jp32TouristConflict(t, a, claim)
	touristCutoverTakeover(t, a, touristCutoverFamily)
	jp32AssertAllReal(t, a)
	touristCutoverAssertSimulatedRefused(t, a)
	jp32AssertLedger(t, a, amount)
}

// jp32SimulatedSenderWork lets the simulated sender activate a plan and pay a
// tourist claim, then delivers the activation a second time.
func jp32SimulatedSenderWork(t *testing.T, a *app, party *a1sParty, amount string) paymentsmodule.TouristClaim {
	t.Helper()
	account := party.vat.accountRef()
	liability := readJSONString(t, a.accountingStore, `SELECT liability_reference FROM liability
		WHERE origin='return' AND account_id = (
			SELECT id FROM taxpayer_account WHERE account_reference=$1
		) ORDER BY id DESC LIMIT 1`, account)
	activation := paymentMessage(paymentsmodule.PlanActivatedAction, map[string]any{
		"plan_reference":    jp32PlanReference,
		"account_reference": account,
		"covered_liabilities": []any{map[string]any{
			"liability_reference": liability, "amount": amount,
		}},
		"instalments": []any{map[string]any{
			"number": 1, "due_date": "2027-01-01", "capital": amount, "interest": "0.00",
		}},
	})
	sendPaymentsMessage(t, a, jp32ActivateKey, activation)
	paymentFamilyDrain(t, a)
	jp32AssertActivatedOnce(t, a, "after the first delivery")

	// The same request again, and the same stored event delivered again,
	// change nothing.
	sendPaymentsMessage(t, a, jp32ActivateKey, activation)
	eventID := readJSONString(t, a.services.PaymentsStore, `SELECT event_id FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`,
		paymentcontract.TypePrefix+paymentsmodule.PlanActivatedAction, jp32PlanReference)
	redeliverOutboxEvent(t, a, a.services.PaymentsStore, "payments.event_delivery", eventID)
	paymentFamilyDrain(t, a)
	jp32AssertActivatedOnce(t, a, "after the replays")

	sellerFIN := readJSONString(t, a.store,
		`SELECT fin FROM type_registration WHERE reference = $1`, party.vat.reference)
	claim := touristCutoverIssueClaim(t, a, sellerFIN)
	touristCutoverValidateExit(t, a, claim)
	sendPaymentsMessage(t, a, "jp32-tourist-paid", paymentMessage(touristCutoverPaidMessage, map[string]any{
		"claim_reference": claim.Reference,
		"amount":          touristCutoverClaimAmount,
		"bank_account":    touristCutoverPayingAccount,
	}))
	paymentFamilyDrain(t, a)
	return claim
}

func jp32AssertActivatedOnce(t *testing.T, a *app, when string) {
	t.Helper()
	if got := readJSONCount(t, a.services.PaymentsStore, `SELECT count(*) FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`,
		paymentcontract.TypePrefix+paymentsmodule.PlanActivatedAction, jp32PlanReference); got != 1 {
		t.Fatalf("plan_activated events %s = %d, want 1", when, got)
	}
	if got := readJSONCount(t, a.accountingStore, `SELECT count(*) FROM plan_marker
		WHERE plan_reference=$1`, jp32PlanReference); got != 1 {
		t.Fatalf("ledger plan markers %s = %d, want 1", when, got)
	}
}

// jp32AssertFamiliesInFlight reads the family list: the plan is work in
// flight, and only the plan and tourist families are still simulated.
func jp32AssertFamiliesInFlight(t *testing.T, a *app) {
	t.Helper()
	for _, family := range jp16Families(t, a) {
		switch family.Family {
		case paymentcontract.FamilyClearing, paymentcontract.FamilyRefund:
			if family.State != paymentsmodule.SenderFamilyStateReal || len(family.WorkInFlight) != 0 {
				t.Fatalf("family %+v, want real without work", family)
			}
		case paymentcontract.FamilyPlan:
			if family.State != paymentsmodule.SenderFamilyStateSimulated || len(family.WorkInFlight) != 1 ||
				family.WorkInFlight[0].Kind != paymentcontract.FamilyPlan ||
				family.WorkInFlight[0].Reference != jp32PlanReference {
				t.Fatalf("plan family = %+v, want simulated with the plan in flight", family)
			}
		default:
			if family.State != paymentsmodule.SenderFamilyStateSimulated {
				t.Fatalf("family %+v, want simulated", family)
			}
		}
	}
}

func jp32AssertAlreadyRealRefused(t *testing.T, a *app) {
	t.Helper()
	step := "take over a real family"
	resp := journeyCall(t, a, step, http.MethodPost,
		paymentsmodule.SenderFamiliesPath+"/"+paymentcontract.FamilyRefund+"/takeover",
		cast.PaymentsOfficer.Token, "")
	journeyConflict(t, step, resp, "/state", "family_already_real")
}

// jp32TakePlanOver switches the plan family while the plan is in flight: the
// module adopts it afterwards, so the plan does not refuse the takeover.
func jp32TakePlanOver(t *testing.T, a *app) {
	t.Helper()
	step := "plan family takeover"
	family := journeyDecodeResponse[paymentsmodule.SenderFamily](t, step,
		journeyCall(t, a, step, http.MethodPost, jp32PlanPath+"/takeover", cast.PaymentsOfficer.Token, ""),
		http.StatusOK)
	if family.Family != paymentcontract.FamilyPlan || family.State != paymentsmodule.SenderFamilyStateReal {
		t.Fatalf("%s = %+v, want real", step, family)
	}
	step = "simulated plan_terminated after switch"
	resp, err := a.do(t.Context(), http.MethodPost, simulatedpayments.Path, testTokenService,
		`{"message":"`+paymentsmodule.PlanTerminatedAction+`","plan_reference":"`+jp32PlanReference+`"}`,
		"jp32-plan-terminated")
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
	problem := journeyProblemResponse(t, step, resp, http.StatusForbidden)
	if len(problem.Errors) != 1 || problem.Errors[0].Reason != paymentFamilySwitched ||
		problem.Errors[0].Pointer != "/family" {
		t.Fatalf("%s problem = %+v", step, problem.Errors)
	}
	if got := readJSONCount(t, a.services.PaymentsStore, `SELECT count(*) FROM payments.outbox
		WHERE subject=$1 AND event_type=$2`, jp32PlanReference,
		paymentcontract.TypePrefix+paymentsmodule.PlanTerminatedAction); got != 0 {
		t.Fatalf("refused plan_terminated appended %d events", got)
	}
}

// jp32AdoptPlan wraps the ledger's plan in a Payments record and proves that
// adopting it again returns the same record.
func jp32AdoptPlan(t *testing.T, a *app, taxpayer, amount string) {
	t.Helper()
	step := "adopt plan"
	body := `{"reference":"` + jp32PlanReference + `"}`
	first := journeyDecodeResponse[paymentsmodule.SenderFamilyAdoption](t, step,
		journeyCall(t, a, step, http.MethodPost, jp32PlanPath+"/adoptions", cast.PaymentsOfficer.Token, body),
		http.StatusCreated)
	again := journeyDecodeResponse[paymentsmodule.SenderFamilyAdoption](t, step+" again",
		journeyCall(t, a, step+" again", http.MethodPost, jp32PlanPath+"/adoptions",
			cast.PaymentsOfficer.Token, body), http.StatusCreated)
	if first.Reference != jp32PlanReference || !first.AdoptedAt.Equal(again.AdoptedAt) ||
		first.Revision != again.Revision {
		t.Fatalf("adoption = %+v then %+v, want the same record", first, again)
	}
	booked, err := (accounting.PlanFactsQuery{Store: a.accountingStore, Pack: a.pack}).
		PlanInstalments(t.Context(), jp32PlanReference)
	if err != nil || len(booked) != 1 || booked[0].LiabilityReference == "" {
		t.Fatalf("ledger plan instalments = %+v, %v", booked, err)
	}
	plans := journeyDecodeResponse[[]paymentsmodule.PlanSummary](t, "list adopted plan",
		journeyCall(t, a, "list adopted plan", http.MethodGet,
			"/api/v1/taxpayers/"+taxpayer+"/plans", cast.PaymentsOfficer.Token, ""), http.StatusOK)
	if len(plans) != 1 || plans[0].Reference != jp32PlanReference ||
		plans[0].State != paymentsmodule.PlanStateActive || len(plans[0].Schedule) != 1 ||
		plans[0].Schedule[0].LiabilityReference != booked[0].LiabilityReference ||
		plans[0].Schedule[0].Capital != amount {
		t.Fatalf("adopted plans = %+v, want one active plan with the ledger's instalment", plans)
	}
}

// jp32PayLastInstalment has T1's plan order paid through the module, which
// sends its own payment_cleared now that the clearing family is real.
func jp32PayLastInstalment(t *testing.T, a *app, amount string) {
	t.Helper()
	step := "compose plan order"
	order := journeyDecodeResponse[paymentsmodule.PaymentOrder](t, step,
		journeyCall(t, a, step, http.MethodPost, paymentsmodule.PaymentOrdersPath, cast.PaymentsOfficer.Token,
			journeyBody(t, step, paymentsmodule.CreatePaymentOrderRequest{
				Kind: paymentsmodule.PaymentOrderKindPlan, PlanReference: jp32PlanReference, Amount: amount,
			})), http.StatusCreated)
	paymentFamilyRecordAndClear(t, a, paymentFamilyService(a), paymentFamilyPayment{
		Channel: "bank_transfer", BankAccount: paymentFamilyCollections, EntryReference: jp32LastPayment,
		Payer: "Plan payer", PaymentAmount: amount,
	}, order.Reference, "jp32-last")
	paymentFamilyDrain(t, a)
}

func jp32AssertCompleted(t *testing.T, a *app) {
	t.Helper()
	plan := journeyDecodeResponse[paymentsmodule.Plan](t, "read completed plan",
		journeyCall(t, a, "read completed plan", http.MethodGet, "/api/v1/plans/"+jp32PlanReference,
			cast.PaymentsOfficer.Token, ""), http.StatusOK)
	if plan.State != paymentsmodule.PlanStateCompleted || len(plan.Schedule) != 1 {
		t.Fatalf("completed plan = %+v, want completed with its whole schedule", plan)
	}
}

// jp32TouristConflict sends the paid claim's reference again with another
// amount before the tourist family is switched; the ledger refuses it and
// books nothing more.
func jp32TouristConflict(t *testing.T, a *app, claim paymentsmodule.TouristClaim) {
	t.Helper()
	sendPaymentsMessage(t, a, "jp32-tourist-changed", paymentMessage(touristCutoverPaidMessage, map[string]any{
		"claim_reference": claim.Reference,
		"amount":          jp32ChangedAmount,
		"bank_account":    touristCutoverPayingAccount,
	}))
	paymentFamilyDrain(t, a)
	if got := readJSONCount(t, a.accountingStore, `SELECT count(*) FROM instruction_refusal
		WHERE source=$1 AND message=$2 AND reference=$3 AND reason=$4`,
		paymentcontract.Source, touristCutoverPaidMessage, claim.Reference, jp32Conflict); got != 1 {
		t.Fatalf("ledger refusals for %s = %d, want 1", claim.Reference, got)
	}
	if got := readJSONCount(t, a.accountingStore, `SELECT count(*) FROM ledger_entry
		WHERE source=$1 AND kind='tourist_refund' AND business_reference=$2`,
		paymentcontract.Source, claim.Reference); got != 1 {
		t.Fatalf("ledger tourist entries for %s = %d, want 1", claim.Reference, got)
	}
}

func jp32AssertAllReal(t *testing.T, a *app) {
	t.Helper()
	families := jp16Families(t, a)
	want := paymentcontract.SenderFamilies()
	if len(families) != len(want) {
		t.Fatalf("sender families = %+v, want %d", families, len(want))
	}
	for index, family := range families {
		if family.Family != want[index] || family.State != paymentsmodule.SenderFamilyStateReal ||
			len(family.WorkInFlight) != 0 {
			t.Fatalf("sender family %d = %+v, want real without work", index, family)
		}
	}
}

// jp32AssertLedger compares Payments with the ledger: one plan_settled, a
// settled instalment equal to the schedule, and no work left in flight.
func jp32AssertLedger(t *testing.T, a *app, amount string) {
	t.Helper()
	if got := readJSONCount(t, a.accountingStore, `SELECT count(*) FROM outbox
		WHERE event_type='io.civiclevy.accounting.plan_settled' AND subject=$1`,
		jp32PlanReference); got != 1 {
		t.Fatalf("ledger plan_settled count = %d, want 1", got)
	}
	booked, err := (accounting.PlanFactsQuery{Store: a.accountingStore, Pack: a.pack}).
		PlanInstalments(t.Context(), jp32PlanReference)
	if err != nil || len(booked) != 1 || booked[0].State != accounting.PlanInstalmentSettled ||
		booked[0].Amount != amount {
		t.Fatalf("ledger plan instalments = %+v, %v, want one settled %s", booked, err, amount)
	}
	work, err := wiring.NewLedgerFacts(a.accountingStore, a.pack).
		WorkInFlight(t.Context(), paymentcontract.Source)
	if err != nil || len(work) != 0 {
		t.Fatalf("work in flight = %+v, %v, want none", work, err)
	}
}
