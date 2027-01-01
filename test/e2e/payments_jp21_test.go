package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	jp21Label         = "paymentsjp21"
	jp21Zero          = "0.00"
	jp21ArrearsDueDay = "2026-11-30"
	jp21PlanDay       = "2027-01-01"
	jp21T2Arrears     = 2000000
	jp21T3Arrears     = 500000
	jp21Instalment    = "2000.00"
	jp21T3Amount      = "5000.00"
	jp21Accelerated   = "16000.00"
	jp21Penalty       = "200.00"
	jp21Standard      = "standard"
	jp21Hardship      = "hardship"
	jp21EqualPrin     = "equal_principal"
	jp21Approve       = "approve"
	jp21EvidenceHash  = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	jp21MakerPointer  = "/maker"
	jp21MakerReason   = "maker_is_approver"
	jp21DefaultDay    = "2027-04-16"
	jp21SupervisorOK  = "supervisor approves"

	jp21AccountsPath  = "/api/v1/taxpayer-accounts/"
	jp21PlansSuffix   = "/plans"
	jp21PlanPath      = "/api/v1/plans/"
	jp21SubmitSuffix  = "/submission"
	jp21DecideSuffix  = "/decision"
	jp21TermSuffix    = "/terminations"
	jp21TermPath      = "/api/v1/plan-terminations/"
	jp21TaxpayersPath = "/api/v1/taxpayers/"

	jp21EventSQL = `SELECT data FROM payments.outbox WHERE event_type = $1 AND subject = $2 ORDER BY id`
)

// jp21Adjust pins the plan interest rate at zero so the capital is the whole
// instalment.
func jp21Adjust(pack *countrypack.Pack) {
	zero, err := domain.ParseDecimal(jp21Zero, 2)
	if err != nil {
		panic(err)
	}
	for i := range pack.Payments.Plans.InterestRates {
		pack.Payments.Plans.InterestRates[i].Value = zero
	}
	// January's plan has instalments due in February, March and April.
	pack.Payments.Plans.SeasonalWeights = []int{1, 1, 2, 3, 1, 1, 1, 1, 1, 1, 1, 1}
}

// jp21AdjustPropose is jp21Adjust with a default that proposes termination
// for two officers to decide instead of terminating at once.
func jp21AdjustPropose(pack *countrypack.Pack) {
	jp21Adjust(pack)
	pack.Payments.Plans.DefaultAction = countrypack.PlanDefaultPropose
}

type jp21Journey struct {
	t *testing.T
	a *app

	t2        *a1sParty
	t3        *a1sParty
	t2Account string
	t3Account string
}

func jp21Start(t *testing.T, adjust func(*countrypack.Pack), withT3 bool) *jp21Journey {
	t.Helper()
	a := startPaymentsApp(t, jp21Label, adjust)
	j := &jp21Journey{t: t, a: a}
	j.t2 = a1sRegisterIndividual(t, a)
	if withT3 {
		j.t3 = a1sRegisterOrganisation(t, a)
	}
	drainPaymentsDelivery(t, a)
	j.t2Account = j.t2.vat.accountRef()
	if withT3 {
		j.t3Account = j.t3.vat.accountRef()
	}
	a1sApplyHandoff(t, a, j.t2.vat.firstPosting("jp21-t2", jp21T2Arrears, jp21ArrearsDueDay))
	if withT3 {
		a1sApplyHandoff(t, a, j.t3.vat.firstPosting("jp21-t3", jp21T3Arrears, jp21ArrearsDueDay))
	}
	drainPaymentsDelivery(t, a)
	j.setDay(jp21PlanDay)
	return j
}

func (j *jp21Journey) setDay(day string) {
	j.t.Helper()
	at, err := time.Parse(time.DateOnly, day)
	if err != nil {
		j.t.Fatalf("parse day %q: %v", day, err)
	}
	j.a.clock.Set(at.Add(12 * time.Hour))
}

func (j *jp21Journey) call(step, method, path, token string, body any) httpResult {
	j.t.Helper()
	return journeyStepRequest(j.t, j.a, step, method, path, token, body)
}

func (j *jp21Journey) readPlan(reference string) paymentsmodule.Plan {
	j.t.Helper()
	return journeyDecodeResponse[paymentsmodule.Plan](j.t, "read plan",
		j.call("read plan", http.MethodGet, jp21PlanPath+reference, cast.PaymentsOfficer.Token, nil),
		http.StatusOK)
}

func (j *jp21Journey) requestPlan(step, token, account string, req paymentsmodule.PlanRequest) httpResult {
	j.t.Helper()
	return j.call(step, http.MethodPost, jp21AccountsPath+account+jp21PlansSuffix, token, req)
}

func (j *jp21Journey) submitPlan(step, token, reference string) paymentsmodule.Plan {
	j.t.Helper()
	return journeyDecodeResponse[paymentsmodule.Plan](j.t, step,
		j.call(step, http.MethodPost, jp21PlanPath+reference+jp21SubmitSuffix, token,
			paymentsmodule.PlanSubmissionRequest{}), http.StatusOK)
}

func (j *jp21Journey) decidePlan(step, token, reference string) httpResult {
	j.t.Helper()
	return j.call(step, http.MethodPost, jp21PlanPath+reference+jp21DecideSuffix, token,
		paymentsmodule.PlanDecisionRequest{Decision: jp21Approve})
}

func (j *jp21Journey) proposeTermination(step, token, plan string) httpResult {
	j.t.Helper()
	return j.call(step, http.MethodPost, jp21PlanPath+plan+jp21TermSuffix, token,
		paymentsmodule.PlanTerminationRequest{Reason: "The taxpayer asked to end the plan."})
}

func (j *jp21Journey) decideTermination(step, token, termination, decision string) httpResult {
	j.t.Helper()
	return j.call(step, http.MethodPost, jp21TermPath+termination+jp21DecideSuffix, token,
		paymentsmodule.PlanTerminationDecisionRequest{Decision: decision, Reason: "Reviewed by the officer."})
}

// openPlan requests, submits and approves a reviewed plan for T2, then lets
// the ledger book it.
func (j *jp21Journey) openPlan(method string, count int) paymentsmodule.Plan {
	t := j.t
	draft := journeyDecodeResponse[paymentsmodule.Plan](t, "request plan",
		j.requestPlan("request plan", cast.Taxpayer.Token, j.t2Account, paymentsmodule.PlanRequest{
			Track: jp21Standard, Instalments: count, Method: method,
			DownPayment: jp21Zero, AcceptedTerms: true,
		}), http.StatusCreated)
	if draft.State != paymentsmodule.PlanStateDraft || draft.Arrears != "20000.00" {
		t.Fatalf("draft plan = %+v, want a draft over 20000.00 of arrears", draft)
	}
	pending := j.submitPlan("submit plan", cast.Taxpayer.Token, draft.Reference)
	if pending.State != paymentsmodule.PlanStatePendingApproval || pending.ApprovedBySystem {
		t.Fatalf("submitted plan = %+v, want pending approval outside the self-service band", pending)
	}
	jp21AssertProblem(t, "owner decides own plan",
		j.decidePlan("owner decides own plan", cast.Taxpayer.Token, draft.Reference),
		http.StatusForbidden, jp21MakerPointer, jp21MakerReason)
	approved := journeyDecodeResponse[paymentsmodule.Plan](t, jp21SupervisorOK,
		j.decidePlan(jp21SupervisorOK, testTokenCheckerSupervisorA, draft.Reference), http.StatusOK)
	if approved.State != paymentsmodule.PlanStateActivating {
		t.Fatalf("approved plan state = %s, want activating until the ledger books it", approved.State)
	}
	drainPaymentsDelivery(t, j.a)
	return j.readPlan(draft.Reference)
}

func jp21AssertProblem(t *testing.T, step string, resp httpResult, status int, pointer, reason string) {
	t.Helper()
	problem := journeyProblemResponse(t, step, resp, status)
	for _, issue := range problem.Errors {
		if issue.Pointer == pointer && issue.Reason == reason && strings.TrimSpace(issue.Detail) != "" {
			return
		}
	}
	t.Fatalf("%s: errors = %+v, want %s %s with detail", step, problem.Errors, pointer, reason)
}

func jp21EventData(t *testing.T, a *app, eventType, subject string) [][]byte {
	t.Helper()
	rows, err := a.services.PaymentsStore.Query(t.Context(), jp21EventSQL, eventType, subject)
	if err != nil {
		t.Fatalf("read %s events: %v", eventType, err)
	}
	data, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("collect %s events: %v", eventType, err)
	}
	return data
}

func jp21EventCount(t *testing.T, a *app, eventType, plan string) int {
	t.Helper()
	return len(jp21EventData(t, a, eventType, plan))
}

// jp21Events counts what a plan has sent so far, in the order the script
// names it.
type jp21Events struct {
	Reminders, InGrace, Defaulted, Terminated int
}

func (j *jp21Journey) events(plan string) jp21Events {
	j.t.Helper()
	return jp21Events{
		Reminders:  jp21EventCount(j.t, j.a, paymentsmodule.PlanInstalmentReminderType, plan),
		InGrace:    jp21EventCount(j.t, j.a, paymentsmodule.PlanInGraceType, plan),
		Defaulted:  jp21EventCount(j.t, j.a, paymentsmodule.PlanDefaultedType, plan),
		Terminated: jp21EventCount(j.t, j.a, paymentcontract.TypePrefix+paymentsmodule.PlanTerminatedAction, plan),
	}
}

func (j *jp21Journey) assertEvents(step, plan string, want jp21Events) {
	j.t.Helper()
	if got := j.events(plan); got != want {
		j.t.Fatalf("%s: plan events = %+v, want %+v", step, got, want)
	}
}

// runWatch runs the plan watch job for a local day and delivers what it sent.
func (j *jp21Journey) runWatch(day string) {
	j.t.Helper()
	j.setDay(day)
	job := paymentsmodule.PlanWatch{Store: j.a.services.PaymentsStore, Pack: j.a.pack, Clock: j.a.clock}
	if err := job.RunDaily(j.t.Context(), "jp21-"+day); err != nil {
		j.t.Fatalf("run plan watch on %s: %v", day, err)
	}
	drainPaymentsDelivery(j.t, j.a)
}

// payInstalment clears one payment against a plan and lets the ledger apply it.
func (j *jp21Journey) payInstalment(party *a1sParty, plan, reference, amount string) {
	j.t.Helper()
	sendPaymentsMessage(j.t, j.a, reference, paymentMessage("payment_cleared", map[string]any{
		"payment_reference": reference, "amount": amount, "currency": j.a.pack.Currency,
		"value_date": j.a.clock.Now().UTC().Format(time.DateOnly),
		"channel":    "bank_transfer", "bank_account": "collections",
		"target": map[string]any{
			"registration_reference": party.vat.reference, "tax_type": "vat", "plan_reference": plan,
		},
	}))
	drainPaymentsDelivery(j.t, j.a)
}

func (j *jp21Journey) ledgerInstalments(plan string) []accounting.PlanInstalment {
	j.t.Helper()
	items, err := (accounting.PlanFactsQuery{Store: j.a.accountingStore, Pack: j.a.pack}).
		PlanInstalments(j.t.Context(), plan)
	if err != nil {
		j.t.Fatalf("ledger instalments of %s: %v", plan, err)
	}
	return items
}

// ledgerFacts reads the ledger's published plan facts once its queued
// recalculations have run, since a balance is incomplete until they do.
func (j *jp21Journey) ledgerFacts(account string) accounting.PlanFacts {
	j.t.Helper()
	worker, err := accounting.NewJobWorker(j.t.Context(), j.a.accountingStore, j.a.clock)
	if err != nil {
		j.t.Fatalf("ledger job worker: %v", err)
	}
	if _, err := worker.ProcessRecalculation(j.t.Context(), j.a.pack); err != nil {
		j.t.Fatalf("ledger recalculation run: %v", err)
	}
	facts, err := (accounting.PlanFactsQuery{Store: j.a.accountingStore, Pack: j.a.pack}).
		PlanFacts(j.t.Context(), account, j.a.clock.Now())
	if err != nil {
		j.t.Fatalf("ledger plan facts of %s: %v", account, err)
	}
	return facts
}

func (j *jp21Journey) plansOf(party *a1sParty) []paymentsmodule.PlanSummary {
	j.t.Helper()
	return journeyDecodeResponse[[]paymentsmodule.PlanSummary](j.t, "list plans",
		j.call("list plans", http.MethodGet, jp21TaxpayersPath+party.taxpayerRef+jp21PlansSuffix,
			cast.PaymentsOfficer.Token, nil), http.StatusOK)
}

// assertScheduleMatchesLedger compares what Payments shows of each instalment
// with what the ledger holds, to the cent and to the state.
func (j *jp21Journey) assertScheduleMatchesLedger(step string, party *a1sParty, plan string, states []string) {
	j.t.Helper()
	ledger := j.ledgerInstalments(plan)
	var shown paymentsmodule.PlanSummary
	for _, item := range j.plansOf(party) {
		if item.Reference == plan {
			shown = item
		}
	}
	if len(ledger) != len(states) || len(shown.Schedule) != len(states) {
		j.t.Fatalf("%s: ledger has %d instalments and Payments %d, want %d",
			step, len(ledger), len(shown.Schedule), len(states))
	}
	for i, want := range states {
		entry, row := shown.Schedule[i], ledger[i]
		if row.State != want || entry.State != want || entry.LiabilityReference != row.LiabilityReference ||
			row.Amount != jp21Instalment || entry.Capital != jp21Instalment || entry.DueDate != row.DueDate {
			j.t.Fatalf("%s: instalment %d Payments %+v ledger %+v, want %s %s", step, i+1, entry, row,
				jp21Instalment, want)
		}
	}
}

func jp21States(settled, unwound int) []string {
	states := make([]string, 10)
	for i := range states {
		switch {
		case i < settled:
			states[i] = accounting.PlanInstalmentSettled
		case i >= 10-unwound:
			states[i] = accounting.PlanInstalmentUnwound
		default:
			states[i] = accounting.PlanInstalmentOpen
		}
	}
	return states
}

func TestJP21ReviewedPlanDefaultsAndAcceleratesOnce(t *testing.T) {
	t.Parallel()
	j := jp21Start(t, jp21Adjust, true)
	j.stepVariableSchedules()
	plan := j.stepReviewedPlanActivates()
	j.stepHardshipAndRefusals()
	j.stepLateInstalmentGraceAndReminder(plan)
	j.stepDefaultAccelerates(plan)
}

// Simulate before activation while the account is eligible. A 14000.00 down
// payment leaves 6000.00 of T2's arrears to finance.
func (j *jp21Journey) stepVariableSchedules() {
	t := j.t
	path := jp21AccountsPath + j.t2Account + "/plan-simulations"
	simulate := func(method string) []paymentsmodule.PlanSimulationInstalment {
		t.Helper()
		req := paymentsmodule.PlanSimulationRequest{
			Track: jp21Standard, Instalments: 3, Method: method, DownPayment: "14000.00",
		}
		sim := journeyDecodeResponse[paymentsmodule.PlanSimulation](t, method,
			j.call(method, http.MethodPost, path, cast.Taxpayer.Token, req), http.StatusOK)
		if sim.Method != method || len(sim.Schedule) != req.Instalments {
			t.Fatalf("%s simulation = %+v", method, sim)
		}
		return sim.Schedule
	}
	seasonal := simulate("seasonal")
	for i, want := range []string{"1000.00", jp21Instalment, "3000.00"} {
		if seasonal[i].Capital != want {
			t.Fatalf("seasonal capital %d = %s, want %s", i+1, seasonal[i].Capital, want)
		}
	}
	var previous int64
	for _, item := range simulate("step_up") {
		amount, err := j.a.pack.MoneyMinor(item.Capital)
		if err != nil || amount < previous || item.Interest != jp21Zero {
			t.Fatalf("step_up instalment %+v after %d minor units: %v", item, previous, err)
		}
		previous = amount
	}
}

func TestJP21VariablePlansSettleAfterReview(t *testing.T) {
	t.Parallel()
	for _, method := range []string{paymentsmodule.PlanMethodSeasonal, paymentsmodule.PlanMethodStepUp} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			j := jp21Start(t, jp21Adjust, false)
			active := j.openPlan(method, 3)
			if active.Method != method || active.State != paymentsmodule.PlanStateActive || len(active.Schedule) != 3 {
				t.Fatalf("booked %s plan = %+v", method, active)
			}
			j.settleVariablePlan(active)
		})
	}
}

func (j *jp21Journey) settleVariablePlan(active paymentsmodule.Plan) {
	j.t.Helper()
	for i, item := range active.Schedule {
		j.setDay(item.DueDate)
		j.payInstalment(j.t2, active.Reference, fmt.Sprintf("PAY-JP21-V-%d", i+1), item.Capital)
		ledger := j.ledgerInstalments(active.Reference)
		if len(ledger) != len(active.Schedule) || ledger[i].Amount != item.Capital || ledger[i].State != accounting.PlanInstalmentSettled {
			j.t.Fatalf("ledger after paying %+v = %+v", item, ledger)
		}
	}
	if got := j.readPlan(active.Reference); got.State != paymentsmodule.PlanStateCompleted {
		j.t.Fatalf("fully paid %s plan = %+v", active.Method, got)
	}
}

type jp21Termination struct {
	Reference      string
	State          string
	Defaulted      bool
	DecisionReason string
}

// terminations reads a plan's termination proposals in the order they opened.
// Payments has no route that lists them, so the journey reads the table.
func (j *jp21Journey) terminations(plan string) []jp21Termination {
	j.t.Helper()
	rows, err := j.a.services.PaymentsStore.Query(j.t.Context(), `SELECT reference, state, defaulted,
		coalesce(decision_reason, '') FROM payments.plan_termination
		WHERE plan_reference = $1 ORDER BY created_at, reference`, plan)
	if err != nil {
		j.t.Fatalf("read terminations of %s: %v", plan, err)
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[jp21Termination])
	if err != nil {
		j.t.Fatalf("collect terminations of %s: %v", plan, err)
	}
	return items
}

func (j *jp21Journey) stepReviewedPlanActivates() string {
	t := j.t
	active := j.openPlan(jp21EqualPrin, 10)
	if active.State != paymentsmodule.PlanStateActive || active.DecidedBy == "" ||
		len(active.InstalmentLiabilityReferences) != 10 {
		t.Fatalf("booked plan = %+v, want active with ten instalment liabilities", active)
	}
	events := jp21EventData(t, j.a, paymentsmodule.PlanApprovedType, active.Reference)
	if len(events) != 1 {
		t.Fatalf("plan_approved events = %d, want 1", len(events))
	}
	var approved paymentsmodule.PlanApproved
	if err := json.Unmarshal(events[0], &approved); err != nil {
		t.Fatalf("decode plan_approved: %v", err)
	}
	if len(approved.Schedule) != 10 {
		t.Fatalf("plan_approved schedule = %+v, want ten instalments", approved.Schedule)
	}
	for _, item := range approved.Schedule {
		if item.Capital != jp21Instalment || item.Interest != jp21Zero {
			t.Fatalf("plan_approved instalment = %+v, want %s without interest", item, jp21Instalment)
		}
	}
	j.assertScheduleMatchesLedger("after activation", j.t2, active.Reference, jp21States(0, 0))
	if holds := j.ledgerFacts(j.t2Account).Holds; len(holds) != 1 {
		t.Fatalf("ledger holds while the plan is active = %+v, want the plan hold", holds)
	}
	return active.Reference
}

func (j *jp21Journey) stepHardshipAndRefusals() {
	t := j.t
	officerRequest := paymentsmodule.PlanRequest{
		Track: jp21Hardship, Instalments: 30, Method: jp21EqualPrin, DownPayment: jp21Zero,
	}
	jp21AssertProblem(t, "officer request without evidence",
		j.requestPlan("officer request without evidence", cast.RefundOfficer.Token, j.t3Account, officerRequest),
		http.StatusUnprocessableEntity, "/acceptance_evidence_sha256", "evidence_required")
	jp21AssertProblem(t, "thirty instalments on the standard track",
		j.requestPlan("long standard plan", cast.Representative.Token, j.t3Account, paymentsmodule.PlanRequest{
			Track: jp21Standard, Instalments: 30, Method: jp21EqualPrin, DownPayment: jp21Zero, AcceptedTerms: true,
		}), http.StatusUnprocessableEntity, "/instalments", "term_too_long")

	officerRequest.AcceptanceEvidenceSHA256 = jp21EvidenceHash
	draft := journeyDecodeResponse[paymentsmodule.Plan](t, "hardship request",
		j.requestPlan("hardship request", cast.RefundOfficer.Token, j.t3Account, officerRequest), http.StatusCreated)
	pending := j.submitPlan("hardship submission", cast.RefundOfficer.Token, draft.Reference)
	if pending.State != paymentsmodule.PlanStatePendingApproval || pending.Track != jp21Hardship ||
		pending.Arrears != jp21T3Amount || pending.Instalments != 30 {
		t.Fatalf("hardship plan = %+v, want %s of arrears pending approval", pending, jp21T3Amount)
	}
	jp21AssertProblem(t, "requester approves hardship plan",
		j.decidePlan("requester approves", cast.RefundOfficer.Token, draft.Reference),
		http.StatusForbidden, jp21MakerPointer, jp21MakerReason)

	completed := j.completeStandardPlan()
	jp21AssertProblem(t, "terminate a completed plan",
		j.proposeTermination("terminate a completed plan", cast.PaymentsOfficer.Token, completed),
		http.StatusConflict, "/state", "plan_not_active")
}

// completeStandardPlan books and settles a one instalment plan for T3 so the
// termination of a completed plan can be refused.
func (j *jp21Journey) completeStandardPlan() string {
	t := j.t
	draft := journeyDecodeResponse[paymentsmodule.Plan](t, "T3 standard request",
		j.requestPlan("T3 standard request", cast.Representative.Token, j.t3Account, paymentsmodule.PlanRequest{
			Track: jp21Standard, Instalments: 1, Method: jp21EqualPrin, DownPayment: jp21Zero, AcceptedTerms: true,
		}), http.StatusCreated)
	approved := j.submitPlan("T3 standard submission", cast.Representative.Token, draft.Reference)
	if approved.State != paymentsmodule.PlanStateActivating || !approved.ApprovedBySystem {
		t.Fatalf("T3 standard plan = %+v, want approved by the system inside the band", approved)
	}
	drainPaymentsDelivery(t, j.a)
	j.payInstalment(j.t3, draft.Reference, "PAY-JP21-T3", jp21T3Amount)
	if got := j.readPlan(draft.Reference); got.State != paymentsmodule.PlanStateCompleted {
		t.Fatalf("T3 plan after its only instalment = %+v, want completed", got)
	}
	return draft.Reference
}

func (j *jp21Journey) stepLateInstalmentGraceAndReminder(plan string) {
	t := j.t
	j.setDay("2027-02-01")
	j.payInstalment(j.t2, plan, "PAY-JP21-1", jp21Instalment)
	j.assertScheduleMatchesLedger("instalment one paid", j.t2, plan, jp21States(1, 0))

	// A proposal to end the plan by one officer is refused to that officer.
	proposed := journeyDecodeResponse[paymentsmodule.PlanTermination](t, "propose termination",
		j.proposeTermination("propose termination", cast.PaymentsOfficer.Token, plan), http.StatusCreated)
	jp21AssertProblem(t, "proposer approves own termination",
		j.decideTermination("proposer approves", cast.PaymentsOfficer.Token, proposed.Reference, jp21Approve),
		http.StatusForbidden, jp21MakerPointer, jp21MakerReason)
	rejected := journeyDecodeResponse[paymentsmodule.PlanTermination](t, "supervisor rejects termination",
		j.decideTermination("supervisor rejects", testTokenCheckerSupervisorA, proposed.Reference, "reject"),
		http.StatusOK)
	if rejected.State != paymentsmodule.PlanTerminationRejected || j.readPlan(plan).State != paymentsmodule.PlanStateActive {
		t.Fatalf("rejected termination = %+v, want a rejected proposal and an active plan", rejected)
	}

	j.runWatch("2027-02-22")
	j.assertEvents("reminder day", plan, jp21Events{Reminders: 1})
	j.runWatch("2027-02-22")
	j.assertEvents("reminder replay", plan, jp21Events{Reminders: 1})

	j.runWatch("2027-03-02")
	j.assertEvents("first day of grace", plan, jp21Events{Reminders: 1, InGrace: 1})
	if got := j.readPlan(plan).State; got != paymentsmodule.PlanStateInGrace {
		t.Fatalf("plan after the due day = %s, want in_grace", got)
	}
	j.setDay("2027-03-10")
	j.payInstalment(j.t2, plan, "PAY-JP21-2", jp21Instalment)
	j.runWatch("2027-03-10")
	if got := j.readPlan(plan).State; got != paymentsmodule.PlanStateActive {
		t.Fatalf("plan after paying inside grace = %s, want active", got)
	}
	j.assertEvents("grace cleared", plan, jp21Events{Reminders: 1, InGrace: 1})
	j.assertScheduleMatchesLedger("two instalments paid", j.t2, plan, jp21States(2, 0))
}

func (j *jp21Journey) stepDefaultAccelerates(plan string) {
	t := j.t
	j.runWatch("2027-04-02")
	j.assertEvents("second late instalment", plan, jp21Events{Reminders: 1, InGrace: 2})
	j.runWatch("2027-04-14")
	j.assertEvents("inside grace", plan, jp21Events{Reminders: 1, InGrace: 2})
	if got := j.readPlan(plan).State; got != paymentsmodule.PlanStateInGrace {
		t.Fatalf("plan on the fourteenth day = %s, want in_grace", got)
	}

	j.runWatch(jp21DefaultDay)
	j.runWatch(jp21DefaultDay)
	j.assertEvents("default", plan, jp21Events{Reminders: 1, InGrace: 2, Defaulted: 1, Terminated: 1})
	j.assertDefaultEvents(plan)
	// The rejected proposal of an officer and the one the job opened.
	if items := j.terminations(plan); len(items) != 2 || items[1].State != paymentsmodule.PlanTerminationApproved ||
		!items[1].Defaulted {
		t.Fatalf("terminations = %+v, want the rejected proposal and one approved default", items)
	}

	terminated := j.readPlan(plan)
	if terminated.State != paymentsmodule.PlanStateTerminated || terminated.AcceleratedAmount != jp21Accelerated {
		t.Fatalf("defaulted plan = %+v, want terminated with %s accelerated", terminated, jp21Accelerated)
	}
	j.assertNoClearanceMessage()
	j.assertAcceleratedLedger(plan, terminated.AcceleratedAmount)
}

func (j *jp21Journey) assertDefaultEvents(plan string) {
	t := j.t
	var defaulted paymentsmodule.PlanDefaulted
	if err := json.Unmarshal(jp21EventData(t, j.a, paymentsmodule.PlanDefaultedType, plan)[0], &defaulted); err != nil {
		t.Fatalf("decode plan_defaulted: %v", err)
	}
	if defaulted.InstalmentNumber != 3 || defaulted.DueDate != "2027-04-01" || defaulted.Amount != jp21Instalment ||
		defaulted.GraceUntil != "2027-04-15" || defaulted.DefaultedOn != jp21DefaultDay {
		t.Fatalf("plan_defaulted = %+v, want instalment 3 due 2027-04-01 defaulted on 2027-04-16", defaulted)
	}
	var sent paymentcontract.PlanTerminated
	raw := jp21EventData(t, j.a, paymentcontract.TypePrefix+paymentsmodule.PlanTerminatedAction, plan)[0]
	if err := json.Unmarshal(raw, &sent); err != nil {
		t.Fatalf("decode plan_terminated: %v", err)
	}
	if sent.PlanReference != plan || sent.Penalty == nil || *sent.Penalty != jp21Penalty {
		t.Fatalf("plan_terminated = %s, want the %s pack penalty", raw, jp21Penalty)
	}
}

// assertNoClearanceMessage reads every outbox the suite can reach and finds no
// message about clearance.
func (j *jp21Journey) assertNoClearanceMessage() {
	t := j.t
	for name, st := range map[string]*store.Store{
		"registry": j.a.store, "filing": j.a.filingStore,
		"accounting": j.a.accountingStore, "payments": j.a.services.PaymentsStore,
	} {
		tables := jp21OutboxTables(t.Context(), st)
		for _, table := range tables {
			count := readJSONCount(t, st, fmt.Sprintf(
				`SELECT count(*) FROM %s WHERE event_type ILIKE '%%clearance%%'`, table))
			if count != 0 {
				t.Fatalf("%s outbox %s has %d clearance messages, want none", name, table, count)
			}
		}
		if len(tables) == 0 {
			t.Fatalf("%s store has no readable outbox", name)
		}
	}
}

func jp21OutboxTables(ctx context.Context, st *store.Store) []string {
	rows, err := st.Query(ctx, `SELECT table_schema || '.' || table_name FROM information_schema.columns
		WHERE column_name = 'event_type' AND table_name LIKE '%outbox' ORDER BY 1`)
	if err != nil {
		return nil
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil
	}
	return tables
}

// assertAcceleratedLedger reads the ledger's own answer: the eight unpaid
// instalments are unwound, one accelerated liability carries their capital and
// the pack penalty, and the plan hold is lifted.
func (j *jp21Journey) assertAcceleratedLedger(plan, shown string) {
	t := j.t
	j.assertScheduleMatchesLedger("after default", j.t2, plan, jp21States(2, 8))
	facts := j.ledgerFacts(j.t2Account)
	if len(facts.Holds) != 0 || facts.ActivePlan != "" || facts.PriorDefaults != 1 {
		t.Fatalf("ledger facts after default = %+v, want no hold, no active plan and one default", facts)
	}
	path := strings.Replace(accounting.AccountLiabilitiesPath, "{account}", j.t2Account, 1)
	items := journeyDecodeResponse[[]jp21Liability](t, "account liabilities",
		j.call("account liabilities", http.MethodGet, path, cast.LedgerMaker.Token, nil), http.StatusOK)
	var accelerated []jp21Liability
	for _, item := range items {
		if item.Origin == "plan_acceleration" {
			accelerated = append(accelerated, item)
		}
	}
	if len(accelerated) != 1 || accelerated[0].OriginReference != plan {
		t.Fatalf("accelerated liabilities = %+v, want one for %s", accelerated, plan)
	}
	detail := journeyDecodeResponse[jp21LiabilityDetail](t, "accelerated liability",
		j.call("accelerated liability", http.MethodGet, "/api/v1/liabilities/"+accelerated[0].LiabilityReference,
			cast.LedgerMaker.Token, nil), http.StatusOK)
	components := map[string]string{}
	for _, component := range detail.Components {
		components[component.Component] = component.Open
	}
	if components["TAXLB"] != shown || components["LRPEN"] != jp21Penalty || len(components) != 2 {
		t.Fatalf("accelerated liability components = %+v, want %s tax and %s penalty", components, shown, jp21Penalty)
	}
}

type jp21Liability struct {
	LiabilityReference string `json:"liability_reference"`
	Origin             string `json:"origin"`
	OriginReference    string `json:"origin_reference"`
}

type jp21LiabilityDetail struct {
	jp21Liability
	Components []struct {
		Component string `json:"component"`
		Open      string `json:"open"`
	} `json:"components"`
}

func TestJP21ProposedDefaultWaitsForTwoOfficers(t *testing.T) {
	t.Parallel()
	j := jp21Start(t, jp21AdjustPropose, false)
	plan := j.openPlan(jp21EqualPrin, 10).Reference

	// The first instalment is late: grace on the 2nd, a proposal after it.
	j.runWatch("2027-02-02")
	j.runWatch("2027-02-16")
	j.runWatch("2027-02-16")
	j.assertEvents("proposed default", plan, jp21Events{InGrace: 1, Defaulted: 1})
	if items := j.terminations(plan); len(items) != 1 || items[0].State != paymentsmodule.PlanTerminationProposed ||
		!items[0].Defaulted {
		t.Fatalf("terminations = %+v, want one open default proposal", items)
	}
	if got := j.readPlan(plan); got.State != paymentsmodule.PlanStateTerminating || got.AcceleratedAmount != "" {
		t.Fatalf("plan while the proposal waits = %+v, want terminating and nothing accelerated", got)
	}

	// Paying the arrears first cancels the proposal and returns the plan to active.
	j.setDay("2027-02-17")
	j.payInstalment(j.t2, plan, "PAY-JP21-P1", jp21Instalment)
	j.runWatch("2027-02-17")
	if items := j.terminations(plan); len(items) != 1 || items[0].State != paymentsmodule.PlanTerminationCancel ||
		items[0].DecisionReason != "arrears_paid" {
		t.Fatalf("terminations after the arrears were paid = %+v, want the proposal cancelled", items)
	}
	if got := j.readPlan(plan).State; got != paymentsmodule.PlanStateActive {
		t.Fatalf("plan after the arrears were paid = %s, want active", got)
	}
	j.assertEvents("cancelled proposal", plan, jp21Events{InGrace: 1, Defaulted: 1})

	// The next late instalment opens a proposal that two officers must decide.
	j.runWatch("2027-03-02")
	j.runWatch("2027-03-16")
	j.assertEvents("second proposal", plan, jp21Events{InGrace: 2, Defaulted: 2})
	items := j.terminations(plan)
	if len(items) != 2 || items[1].State != paymentsmodule.PlanTerminationProposed {
		t.Fatalf("terminations = %+v, want a second open proposal", items)
	}
	j.decideProposedDefault(plan, items[1].Reference)
}

// decideProposedDefault walks the two officers through a proposed default.
func (j *jp21Journey) decideProposedDefault(plan, termination string) {
	t := j.t
	jp21AssertProblem(t, "commissioner decides before the supervisor",
		j.decideTermination("commissioner first", cast.Commissioner.Token, termination, jp21Approve),
		http.StatusForbidden, "/roles", "role_not_in_band")
	first := journeyDecodeResponse[paymentsmodule.PlanTermination](t, "supervisor approves termination",
		j.decideTermination(jp21SupervisorOK, testTokenCheckerSupervisorA, termination, jp21Approve),
		http.StatusOK)
	if first.State != paymentsmodule.PlanTerminationProposed {
		t.Fatalf("termination after one officer = %+v, want still proposed", first)
	}
	j.assertEvents("one officer decided", plan, jp21Events{InGrace: 2, Defaulted: 2})
	jp21AssertProblem(t, "supervisor votes twice",
		j.decideTermination("supervisor votes twice", testTokenCheckerSupervisorA, termination, jp21Approve),
		http.StatusConflict, "/approval", "already_voted")
	second := journeyDecodeResponse[paymentsmodule.PlanTermination](t, "commissioner approves termination",
		j.decideTermination("commissioner approves", cast.Commissioner.Token, termination, jp21Approve),
		http.StatusOK)
	if second.State != paymentsmodule.PlanTerminationApproved {
		t.Fatalf("termination after two officers = %+v, want approved", second)
	}
	drainPaymentsDelivery(t, j.a)
	j.assertEvents("two officers decided", plan, jp21Events{InGrace: 2, Defaulted: 2, Terminated: 1})
	got := j.readPlan(plan)
	if got.State != paymentsmodule.PlanStateTerminated || got.AcceleratedAmount != "18000.00" {
		t.Fatalf("plan after two officers = %+v, want terminated with 18000.00 accelerated", got)
	}
	j.assertScheduleMatchesLedger("after the proposed default", j.t2, plan, jp21States(1, 9))
}
