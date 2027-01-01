package e2e

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	jp22ClaimAmount      = "2500.00"
	jp22InstalmentAmount = "1000.00"
	jp22HalfInstalment   = "500.00"
	jp22Zero             = "0.00"
	jp22OpenCapital      = "7500.00"
	jp22DebtMinor        = 10000_00
	jp22CreditMinor      = -2500_00
	jp22DebtDueDay       = "2026-11-30"
	jp22FirstDueDay      = "2027-01-15"
	jp22GraceRunDay      = "2027-01-16"
	jp22DefaultRunDay    = "2027-02-01"
	jp22Refund           = "REF-JP22"
	jp22Rationale        = "The reserved credit and supporting facts were checked."
	jp22ClaimsRoot       = "/api/v1/refund-claims/"
	jp22PlanRoot         = "/api/v1/plans/"
	jp22StateSettled     = "settled_by_set_off"
	jp22StateSettledInst = "settled"
	jp22StateOpen        = "open"
	jp22TailFirst        = "tail_first"
	jp22Excluded         = "excluded"
	jp22Instalments      = 10
)

type jp22Journey struct {
	t      *testing.T
	a      *app
	party  *a1sParty
	income *a1sRegistration
	plan   paymentsmodule.PlanSummary
	refs   []string
}

// TestJP22RefundSetOffTakesPlanTailFirst proves a refund's set-off settles a
// plan's last instalments first, leaves the next due day alone and still lets
// the plan default when the next instalment is missed.
func TestJP22RefundSetOffTakesPlanTailFirst(t *testing.T) {
	t.Parallel()
	j := jp22Start(t, jp22TailFirst)
	j.setup()
	j.reserveAndAdopt()
	j.approve()
	j.assertSetOffAndResidual()
	j.assertPlanReduced()
	j.assertReplayMarksOnce()
	j.assertSecondPlanRefused()
	j.assertLedger()
	j.assertDefault()
}

func jp22Start(t *testing.T, planInstalments string) *jp22Journey {
	t.Helper()
	a := startPaymentsApp(t, "paymentsjp22", jp22PackAdjust(planInstalments))
	return &jp22Journey{t: t, a: a}
}

func jp22PackAdjust(planInstalments string) func(*countrypack.Pack) {
	return func(pack *countrypack.Pack) {
		zero, err := domain.ParseDecimal("0.00", 2)
		if err != nil {
			panic(err)
		}
		for index := range pack.Payments.Plans.InterestRates {
			pack.Payments.Plans.InterestRates[index].Value = zero
		}
		pack.Accounting.SetOff.PlanInstalments = planInstalments
	}
}

func (j *jp22Journey) setup() {
	t := j.t
	t.Helper()
	j.party = a1sRegisterOrganisation(t, j.a)
	j.income = a1sActivateType(j.party, a1sIncomeTax, "income_annual")
	j.drain()
	recordClosurePayoutBy(t, j.a, j.party.taxpayerRef, "PAYOUTJP2201",
		paymentsmodule.PayoutAccountStateVerified, j.party.owner)
	a1sApplyHandoff(t, j.a, j.party.vat.firstPosting("jp22-credit", jp22CreditMinor, ""))
	a1sApplyHandoff(t, j.a, j.income.firstPosting("jp22-debt", jp22DebtMinor, jp22DebtDueDay))
	j.openPlan()
}

func (j *jp22Journey) openPlan() {
	t := j.t
	t.Helper()
	body := map[string]any{
		"track": "standard", "instalments": jp22Instalments, "method": "equal_principal",
		"down_payment": jp22Zero, "accepted_terms": true,
	}
	path := strings.Replace(paymentsmodule.PlansPath, "{account}", j.income.accountRef(), 1)
	draft := journeyDecodeResponse[paymentsmodule.Plan](t, "request plan",
		journeyStepRequest(t, j.a, "request plan", http.MethodPost, path, j.party.owner, body),
		http.StatusCreated)
	submitted := journeyStepRequest(t, j.a, "submit plan", http.MethodPost,
		jp22PlanRoot+draft.Reference+"/submission", j.party.owner,
		paymentsmodule.PlanSubmissionRequest{Revision: draft.Revision})
	journeyStatus(t, "submit plan", submitted, http.StatusOK)
	j.drain()
	j.recalculate()
	j.plan = j.readPlan(draft.Reference)
	if j.plan.State != paymentsmodule.PlanStateActive || len(j.plan.Schedule) != jp22Instalments {
		t.Fatalf("plan after activation = %+v, want active with ten instalments", j.plan)
	}
	for _, item := range j.plan.Schedule {
		if item.Capital != jp22InstalmentAmount || item.Interest != jp22Zero || item.LiabilityReference == "" {
			t.Fatalf("plan instalment = %+v, want 1000.00 capital and no interest", item)
		}
		j.refs = append(j.refs, item.LiabilityReference)
	}
	if first := j.plan.Schedule[0].DueDate; first != jp22FirstDueDay {
		t.Fatalf("first instalment due day = %s, want %s", first, jp22FirstDueDay)
	}
}

// readPlan reads the taxpayer's plan list, which carries each instalment's
// ledger state; the single plan read shows only the pinned schedule.
func (j *jp22Journey) readPlan(reference string) paymentsmodule.PlanSummary {
	t := j.t
	t.Helper()
	path := strings.Replace(paymentsmodule.TaxpayerPlansPath, "{taxpayer_reference}", j.party.taxpayerRef, 1)
	resp := journeyCall(t, j.a, "list plans", http.MethodGet, path, j.party.owner, "")
	for _, plan := range journeyDecodeResponse[[]paymentsmodule.PlanSummary](t, "list plans", resp, http.StatusOK) {
		if plan.Reference == reference {
			return plan
		}
	}
	t.Fatalf("plan %s is not in the taxpayer's plan list", reference)
	return paymentsmodule.PlanSummary{}
}

// reserveAndAdopt puts the credit claim in Payments the way the refund family
// does after its takeover: the claim API's net credit ceiling counts the
// plan's instalments as debt, and the set-off is what settles them.
func (j *jp22Journey) reserveAndAdopt() {
	t := j.t
	t.Helper()
	sendPaymentsMessage(t, j.a, "jp22-reserve", paymentMessage("refund_reservation_requested", map[string]any{
		"refund_reference":  jp22Refund,
		"account_reference": j.party.vat.accountRef(),
		"amount":            jp22ClaimAmount,
	}))
	j.drain()
	ledger := refundLedger(t, j.a, jp22Refund)
	if ledger.Reservation == nil || ledger.Reservation.State != "active" ||
		ledger.Reservation.Amount != jp22ClaimAmount {
		t.Fatalf("ledger reservation = %+v, want active %s", ledger.Reservation, jp22ClaimAmount)
	}
	family := paymentsmodule.SenderFamiliesPath + "/refund"
	journeyStatus(t, "refund family takeover", journeyCall(t, j.a, "refund family takeover",
		http.MethodPost, family+"/takeover", cast.PaymentsOfficer.Token, ""), http.StatusOK)
	adopted := journeyStepRequest(t, j.a, "adopt reserved refund", http.MethodPost, family+"/adoptions",
		cast.PaymentsOfficer.Token, paymentsmodule.SenderFamilyAdoptionRequest{Reference: jp22Refund})
	journeyStatus(t, "adopt reserved refund", adopted, http.StatusCreated)
	if claim := j.readClaim(); claim.State != "reserved" || claim.Amount != jp22ClaimAmount {
		t.Fatalf("adopted claim = %+v, want reserved %s", claim, jp22ClaimAmount)
	}
}

func (j *jp22Journey) readClaim() paymentsmodule.RefundClaim {
	t := j.t
	t.Helper()
	resp := journeyCall(t, j.a, "read claim", http.MethodGet, jp22ClaimsRoot+jp22Refund,
		cast.RefundOfficer.Token, "")
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, "read claim", resp, http.StatusOK)
}

// approve recommends the claim, refuses the maker's own decision and approves
// it as the refund approver, repeating the approval under one key.
func (j *jp22Journey) approve() {
	t := j.t
	t.Helper()
	recommended := journeyStepRequest(t, j.a, "recommend claim", http.MethodPost,
		jp22ClaimsRoot+jp22Refund+"/recommendation", cast.RefundOfficer.Token,
		map[string]any{"rationale": jp22Rationale})
	journeyStatus(t, "recommend claim", recommended, http.StatusOK)
	vote := map[string]any{"decision": "approve", "rationale": jp22Rationale}
	same := j.decide(cast.RefundOfficer.Token, vote, "")
	jp10RequireProblem(t, "maker approves own recommendation", same, http.StatusForbidden,
		string(domain.ReasonMakerIsApprover), "")
	first := j.decide(cast.RefundApprover.Token, vote, "jp22-approve")
	claim := journeyDecodeResponse[paymentsmodule.RefundClaim](t, "approve claim", first, http.StatusOK)
	if claim.State != "approved" {
		t.Fatalf("approved claim = %+v", claim)
	}
	replay := j.decide(cast.RefundApprover.Token, vote, "jp22-approve")
	if replay.Status != http.StatusOK || string(replay.Body) != string(first.Body) {
		t.Fatalf("replayed approval = %d %s, want the first response %s", replay.Status, replay.Body, first.Body)
	}
	j.drain()
}

func (j *jp22Journey) decide(token string, body map[string]any, key string) httpResult {
	t := j.t
	t.Helper()
	resp, err := j.a.do(t.Context(), http.MethodPost, jp22ClaimsRoot+jp22Refund+"/decision", token,
		journeyBody(t, "decide claim", body), key)
	if err != nil {
		t.Fatalf("decide claim: %v", err)
	}
	return resp
}

// assertSetOffAndResidual checks refund_ready's set-offs run from instalment
// 10 backwards and leave nothing to pay out.
func (j *jp22Journey) assertSetOffAndResidual() {
	t := j.t
	t.Helper()
	claim := j.readClaim()
	if claim.State != jp22StateSettled || claim.NetResidual != jp22Zero || claim.VoucherNumber == "" {
		t.Fatalf("claim after refund_ready = %+v, want settled by set-off with no residual", claim)
	}
	want := []struct{ ref, amount string }{
		{j.refs[9], jp22InstalmentAmount}, {j.refs[8], jp22InstalmentAmount}, {j.refs[7], jp22HalfInstalment},
	}
	if len(claim.SetOffs) != len(want) {
		t.Fatalf("claim set-offs = %+v, want three lines", claim.SetOffs)
	}
	for index, line := range claim.SetOffs {
		if line.LiabilityReference != want[index].ref || line.Amount != want[index].amount {
			t.Fatalf("set-off %d = %+v, want %s %s", index, line, want[index].ref, want[index].amount)
		}
	}
}

func (j *jp22Journey) assertPlanReduced() {
	t := j.t
	t.Helper()
	plan := j.readPlan(j.plan.Reference)
	if plan.State != paymentsmodule.PlanStateActive || plan.NextDueDay != jp22FirstDueDay {
		t.Fatalf("reduced plan = %+v, want active with next due day %s", plan, jp22FirstDueDay)
	}
	for index, item := range plan.Schedule {
		want := jp22StateOpen
		if index >= 8 {
			want = jp22StateSettledInst
		}
		if item.State != want || item.DueDate != j.plan.Schedule[index].DueDate {
			t.Fatalf("instalment %d after set-off = %+v, want %s on its original day %s",
				item.Number, item, want, j.plan.Schedule[index].DueDate)
		}
	}
	eighth := j.readLiability(j.refs[7])
	if eighth.Settlement != "part_settled" || eighth.Open != jp22HalfInstalment {
		t.Fatalf("instalment 8 liability = %+v, want 500.00 open", eighth)
	}
	notice := j.readReducedNotice()
	if !slices.Equal(notice.SettledInstalments, []int{9, 10}) ||
		notice.LastDueDay != j.plan.Schedule[7].DueDate || len(notice.Instalments) != 8 {
		t.Fatalf("plan_reduced notice = %+v, want instalments 9 and 10 settled over eight open", notice)
	}
}

func (j *jp22Journey) readLiability(reference string) jp10Liability {
	t := j.t
	t.Helper()
	path := strings.Replace(accounting.LiabilityPath, "{liability}", reference, 1)
	resp := journeyCall(t, j.a, "read liability", http.MethodGet, path, cast.LedgerMaker.Token, "")
	return journeyDecodeResponse[jp10Liability](t, "read liability", resp, http.StatusOK)
}

func (j *jp22Journey) reducedCount() int64 {
	return readJSONCount(j.t, j.a.services.PaymentsStore,
		`SELECT count(*) FROM payments.outbox WHERE event_type=$1 AND subject=$2`,
		paymentsmodule.PlanReducedType, j.plan.Reference)
}

// readReducedNotice decodes the committed notice; no route exposes it.
func (j *jp22Journey) readReducedNotice() paymentsmodule.PlanReduced {
	t := j.t
	t.Helper()
	if got := j.reducedCount(); got != 1 {
		t.Fatalf("plan_reduced notices = %d, want exactly one", got)
	}
	raw := readJSONString(t, j.a.services.PaymentsStore,
		`SELECT data::text FROM payments.outbox WHERE event_type=$1 AND subject=$2`,
		paymentsmodule.PlanReducedType, j.plan.Reference)
	var notice paymentsmodule.PlanReduced
	if err := json.Unmarshal([]byte(raw), &notice); err != nil {
		t.Fatalf("decode plan_reduced: %v", err)
	}
	return notice
}

// assertReplayMarksOnce delivers instalment 10's settlement fact a second
// time and expects the same marks and one notice.
func (j *jp22Journey) assertReplayMarksOnce() {
	t := j.t
	t.Helper()
	before := j.settledOn()
	eventID := readJSONString(t, j.a.accountingStore,
		`SELECT event_id FROM accounting.outbox WHERE event_type=$1 AND subject=$2
		 ORDER BY event_id DESC LIMIT 1`,
		"io.civiclevy.accounting.liability_settlement_changed", j.refs[9])
	redeliverOutboxEvent(t, j.a, j.a.accountingStore, "accounting.event_delivery", eventID)
	j.drain()
	if after := j.settledOn(); !slices.Equal(before, after) {
		t.Fatalf("settled days after redelivery = %v, want %v", after, before)
	}
	if got := j.reducedCount(); got != 1 {
		t.Fatalf("plan_reduced notices after redelivery = %d, want 1", got)
	}
}

func (j *jp22Journey) settledOn() []string {
	t := j.t
	t.Helper()
	rows, err := j.a.services.PaymentsStore.Query(t.Context(),
		`SELECT COALESCE(settled_on::text, '') FROM payments.plan_instalment
		 WHERE plan_reference=$1 ORDER BY number`, j.plan.Reference)
	if err != nil {
		t.Fatalf("read settled days: %v", err)
	}
	defer rows.Close()
	var days []string
	for rows.Next() {
		var day string
		if err := rows.Scan(&day); err != nil {
			t.Fatalf("scan settled day: %v", err)
		}
		days = append(days, day)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read settled days: %v", err)
	}
	return days
}

// assertSecondPlanRefused simulates another plan on the account while the
// reduced plan is active.
func (j *jp22Journey) assertSecondPlanRefused() {
	t := j.t
	t.Helper()
	path := strings.Replace(paymentsmodule.PlanSimulationsPath, "{account}", j.income.accountRef(), 1)
	resp := journeyStepRequest(t, j.a, "simulate second plan", http.MethodPost, path, j.party.owner,
		paymentsmodule.PlanSimulationRequest{
			Track: "standard", Instalments: 2, Method: "equal_principal", DownPayment: jp22Zero,
		})
	jp10RequireProblem(t, "simulate second plan", resp, http.StatusConflict,
		string(domain.ReasonPlanAlreadyActive), "/active_plan")
}

// assertLedger compares Payments with the ledger's own figures: the plan's
// open capital fell by exactly the claim, and no payable remains.
func (j *jp22Journey) assertLedger() {
	t := j.t
	t.Helper()
	instalments, err := (accounting.PlanFactsQuery{Store: j.a.accountingStore, Pack: j.a.pack}).
		PlanInstalments(t.Context(), j.plan.Reference)
	if err != nil || len(instalments) != jp22Instalments {
		t.Fatalf("ledger plan instalments = %+v, %v", instalments, err)
	}
	var open int64
	for _, item := range instalments {
		liability := j.readLiability(item.LiabilityReference)
		minor, err := j.a.pack.Money(liability.Open)
		if err != nil {
			t.Fatalf("parse open amount %q: %v", liability.Open, err)
		}
		open += minor.MinorUnits()
		if item.DueDate != j.plan.Schedule[item.Number-1].DueDate {
			t.Fatalf("ledger instalment %d due day = %s, want %s",
				item.Number, item.DueDate, j.plan.Schedule[item.Number-1].DueDate)
		}
	}
	want, err := j.a.pack.Money(jp22OpenCapital)
	if err != nil || open != want.MinorUnits() {
		t.Fatalf("open plan capital = %d minor, want %s (err %v)", open, jp22OpenCapital, err)
	}
	ledger := refundLedger(t, j.a, jp22Refund)
	if ledger.Payable != nil || len(ledger.SetOffs) != 3 {
		t.Fatalf("refund ledger = %+v, want three set-offs and no payable", ledger)
	}
	credit := ledgerBalance(t, j.a, j.party.vat.reference)
	if credit.Amount != jp22Zero || credit.ReservedCredit != jp22Zero {
		t.Fatalf("VAT balance after set-off = %+v, want no credit left", credit)
	}
}

// assertDefault leaves instalment 1 unpaid past its grace: the job first
// warns, then the plan defaults as any plan does.
func (j *jp22Journey) assertDefault() {
	t := j.t
	t.Helper()
	j.runWatch(jp22GraceRunDay, "jp22-watch-grace")
	if plan := j.readPlan(j.plan.Reference); plan.State != paymentsmodule.PlanStateInGrace {
		t.Fatalf("plan after the first unpaid day = %s, want in_grace", plan.State)
	}
	j.runWatch(jp22DefaultRunDay, "jp22-watch-default")
	defaulted := readJSONCount(t, j.a.services.PaymentsStore,
		`SELECT count(*) FROM payments.outbox WHERE event_type=$1 AND subject=$2`,
		paymentsmodule.PlanDefaultedType, j.plan.Reference)
	if defaulted != 1 {
		t.Fatalf("plan_defaulted notices = %d, want 1", defaulted)
	}
	j.drain()
	state := j.readPlan(j.plan.Reference).State
	if state != paymentsmodule.PlanStateTerminating && state != paymentsmodule.PlanStateTerminated {
		t.Fatalf("plan after the grace ended = %s, want terminating or terminated", state)
	}
}

func (j *jp22Journey) runWatch(day, requestID string) {
	t := j.t
	t.Helper()
	at, err := time.Parse(time.DateOnly, day)
	if err != nil {
		t.Fatalf("parse watch day %q: %v", day, err)
	}
	j.a.clock.Set(at.Add(12 * time.Hour))
	job := paymentsmodule.PlanWatch{Store: j.a.services.PaymentsStore, Pack: j.a.pack, Clock: j.a.clock}
	if err := job.RunDaily(t.Context(), requestID); err != nil {
		t.Fatalf("run plan watch %s: %v", requestID, err)
	}
}

// recalculate runs the ledger's recalculation job once. Booking a plan queues
// a recalculation per instalment, and the ledger reports its balance as
// incomplete until the queue is empty.
func (j *jp22Journey) recalculate() {
	t := j.t
	t.Helper()
	worker, err := accounting.NewJobWorker(t.Context(), j.a.accountingStore, j.a.clock)
	if err != nil {
		t.Fatalf("build ledger job worker: %v", err)
	}
	if _, err := worker.ProcessRecalculation(t.Context(), j.a.pack); err != nil {
		t.Fatalf("run ledger recalculation: %v", err)
	}
}

// drain steps production delivery until quiet.
func (j *jp22Journey) drain() {
	t := j.t
	t.Helper()
	start := j.a.clock.Now()
	defer j.a.clock.Set(start)
	for range 30 {
		result, err := j.a.services.DispatchPass(t.Context())
		if err != nil {
			t.Fatalf("payments delivery pass: %v", err)
		}
		if result.DeadLettered != 0 {
			t.Fatalf("payments delivery dead-lettered %d events", result.DeadLettered)
		}
		if result.Failed != 0 {
			j.a.clock.Set(j.a.clock.Now().Add(time.Minute))
			continue
		}
		if result.Acknowledged == 0 {
			return
		}
	}
	t.Fatal("payments delivery did not become quiet")
}

// TestJP22ExcludedPlanInstalmentsLeaveThePlanUntouched runs the same refund
// with plan instalments left out of set-off: the whole claim stays as a
// residual and the plan keeps all of its open capital.
func TestJP22ExcludedPlanInstalmentsLeaveThePlanUntouched(t *testing.T) {
	t.Parallel()
	j := jp22Start(t, jp22Excluded)
	j.setup()
	j.reserveAndAdopt()
	j.approve()
	claim := j.readClaim()
	if claim.State != "awaiting_funding" || claim.NetResidual != jp22ClaimAmount || len(claim.SetOffs) != 0 {
		t.Fatalf("claim with excluded plan instalments = %+v, want the whole amount as residual", claim)
	}
	plan := j.readPlan(j.plan.Reference)
	for _, item := range plan.Schedule {
		if item.State != jp22StateOpen {
			t.Fatalf("instalment %d = %+v, want open", item.Number, item)
		}
	}
	if got := j.reducedCount(); got != 0 {
		t.Fatalf("plan_reduced notices = %d, want none", got)
	}
	if ledger := refundLedger(t, j.a, jp22Refund); len(ledger.SetOffs) != 0 {
		t.Fatalf("refund ledger set-offs = %+v, want none", ledger.SetOffs)
	}
}

// TestJP22UnknownPlanAllocationFailsToLoad shows a pack with an unknown plan
// payment allocation order is refused at load and names the setting.
func TestJP22UnknownPlanAllocationFailsToLoad(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../internal/countrypack/packs/republic-of-example.json")
	if err != nil {
		t.Fatalf("read reference pack: %v", err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("decode reference pack: %v", err)
	}
	plans := document["accounting"].(map[string]any)["plans"].(map[string]any)
	plans["allocation"] = "newest_instalment_first"
	mutated, err := json.Marshal(document)
	if err != nil {
		t.Fatalf("encode mutated pack: %v", err)
	}
	if _, err := countrypack.Load(mutated, newMutableClock(testInstant)); err == nil ||
		!strings.Contains(err.Error(), countrypack.PlanAllocationSetting) {
		t.Fatalf("load pack with unknown allocation = %v, want an error naming %s",
			err, countrypack.PlanAllocationSetting)
	}
}

// TestJP22PlanPaymentFollowsTheAllocationOrder pays 2,000.00 against two due
// instalments of 1,000.00 capital and 50.00 interest under each order.
func TestJP22PlanPaymentFollowsTheAllocationOrder(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, allocation string
		open             [2]string
	}{
		{"principal first", countrypack.PlanAllocationPrincipalFirst, [2]string{"50.00", "50.00"}},
		{"oldest instalment first", countrypack.PlanAllocationOldestInstalmentFirst, [2]string{"0.00", "100.00"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			a := startPaymentsApp(t, "paymentsjp22alloc", func(pack *countrypack.Pack) {
				pack.Accounting.Plans.Allocation = c.allocation
			})
			party := a1sRegisterIndividual(t, a)
			drainPaymentsDelivery(t, a)
			a1sApplyHandoff(t, a, party.vat.firstPosting("jp22-arrears", 2000_00, jp22DebtDueDay))
			jp22BookInterestPlan(t, a, party)
			jp22PayPlan(t, a, party)
			instalments := jp22PlanFacts(t, a)
			for index, want := range c.open {
				got := jp22LiabilityOpen(t, a, instalments[index].LiabilityReference)
				if got != want {
					t.Fatalf("instalment %d open = %s, want %s under %s", index+1, got, want, c.allocation)
				}
			}
		})
	}
}

const (
	jp22PlanVariantRef = "plan-jp22-variant"
	jp22PlanPayment    = "PAY-JP22-PLAN"
)

// jp22BookInterestPlan books a plan of two due instalments, each of 1,000.00
// capital and 50.00 interest, over the party's 2,000.00 arrears.
func jp22BookInterestPlan(t *testing.T, a *app, party *a1sParty) {
	t.Helper()
	account := party.vat.accountRef()
	path := strings.Replace("/api/v1/taxpayer-accounts/{account}/liabilities", "{account}", account, 1)
	items := journeyDecodeResponse[[]jp10Liability](t, "read arrears",
		journeyCall(t, a, "read arrears", http.MethodGet, path, cast.LedgerMaker.Token, ""), http.StatusOK)
	if len(items) != 1 || items[0].Open != "2000.00" {
		t.Fatalf("arrears = %+v, want one open liability of 2000.00", items)
	}
	sendPaymentsMessage(t, a, "jp22-plan-activated", paymentMessage("plan_activated", map[string]any{
		"plan_reference":    jp22PlanVariantRef,
		"account_reference": account,
		"covered_liabilities": []any{map[string]any{
			"liability_reference": items[0].LiabilityReference, "amount": "2000.00",
		}},
		"instalments": []any{
			map[string]any{"number": 1, "due_date": "2026-12-01", "capital": jp22InstalmentAmount, "interest": "50.00"},
			map[string]any{"number": 2, "due_date": "2026-12-10", "capital": jp22InstalmentAmount, "interest": "50.00"},
		},
	}))
	drainPaymentsDelivery(t, a)
}

// jp22PayPlan clears a 2,000.00 payment that names the plan.
func jp22PayPlan(t *testing.T, a *app, party *a1sParty) {
	t.Helper()
	sendPaymentsMessage(t, a, "jp22-plan-payment", paymentMessage("payment_cleared", map[string]any{
		"payment_reference": jp22PlanPayment,
		"amount":            "2000.00",
		"currency":          a.pack.Currency,
		"value_date":        a.clock.Now().UTC().Format(time.DateOnly),
		"channel":           "bank_transfer",
		"bank_account":      bankFileAccount,
		"target": map[string]any{
			"registration_reference": party.vat.reference,
			"tax_type":               a1sVAT,
			"plan_reference":         jp22PlanVariantRef,
		},
	}))
	drainPaymentsDelivery(t, a)
}

func jp22PlanFacts(t *testing.T, a *app) []accounting.PlanInstalment {
	t.Helper()
	facts, err := (accounting.PlanFactsQuery{Store: a.accountingStore, Pack: a.pack}).
		PlanInstalments(t.Context(), jp22PlanVariantRef)
	if err != nil || len(facts) != 2 {
		t.Fatalf("ledger plan instalments = %+v, %v", facts, err)
	}
	return facts
}

func jp22LiabilityOpen(t *testing.T, a *app, reference string) string {
	t.Helper()
	path := strings.Replace(accounting.LiabilityPath, "{liability}", reference, 1)
	resp := journeyCall(t, a, "read instalment liability", http.MethodGet, path, cast.LedgerMaker.Token, "")
	return journeyDecodeResponse[jp10Liability](t, "read instalment liability", resp, http.StatusOK).Open
}
