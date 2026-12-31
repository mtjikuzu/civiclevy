package payments

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	downPaymentPlanDay      = "2026-12-15"
	downPaymentPlanUntil    = "2027-01-14"
	downPaymentLiability    = "LIA-1"
	downPaymentAmount       = "1000.00"
	downPaymentFinanced     = "4000.00"
	downPaymentEntryRef     = "E-DOWN-1"
	downPaymentBookedEvent  = "evt-down-booked"
	downPaymentRefusedEvent = "evt-down-refused"
)

func newDownPaymentPlanFixture(t *testing.T) (*planServiceFixture, Plan) {
	t.Helper()
	f := newPlanServiceFixture(t, "5000.00")
	share, err := domain.ParseDecimal("0.20", 9)
	if err != nil {
		t.Fatal(err)
	}
	f.pack.Payments.Plans.DownPaymentShare = share
	h := NewPlanHandler(f.svc)
	rec := planServiceHTTP(t, h, planOwner(), http.MethodPost, PlansPath,
		`{"track":"standard","instalments":10,"method":"annuity",`+
			`"down_payment":"1000.00","accepted_terms":true}`)
	draft := decodePlanResponse(t, rec, http.StatusCreated)
	return f, submitPlanThroughHTTP(t, h, planOwner(), draft.Reference)
}

func planDownPaymentOrder(t *testing.T, f *planServiceFixture, planRef string) (storedPaymentOrder, []storedPaymentOrderLine) {
	t.Helper()
	row, err := scanPaymentOrder(f.st.QueryRow(t.Context(), `SELECT `+paymentOrderColumns+`
		FROM payments.payment_order WHERE plan_reference = $1 AND kind = $2
		ORDER BY created_at, reference LIMIT 1`, planRef, PaymentOrderKindComposed))
	if err != nil {
		t.Fatalf("load down payment order: %v", err)
	}
	lines, err := loadPaymentOrderLines(t.Context(), f.st, row.Reference)
	if err != nil {
		t.Fatalf("load down payment lines: %v", err)
	}
	return row, lines
}

func clearDownPaymentPayment(t *testing.T, f *planServiceFixture, orderRef string) Payment {
	t.Helper()
	svc := NewPaymentService(PaymentDeps{Store: f.st, Pack: f.pack, Clock: f.clock})
	req := bankPaymentRequest()
	req.EntryReference = downPaymentEntryRef
	req.Amount = downPaymentAmount
	req.PaymentReference = orderRef
	created := recordPayment(t, svc, req)
	cleared, err := svc.Clear(t.Context(), paymentTestReader(), paymentTestRequest, created.Reference)
	if err != nil {
		t.Fatalf("clear down payment: %v", err)
	}
	return cleared
}

func downPaymentAllocatedData(part, account string) string {
	return fmt.Sprintf(`{"schema_id":"PaymentAllocated","schema_version":1,
		"payment_reference":%q,"account_reference":%q,
		"allocations":[{"liability_reference":%q,"component":%q,"amount":%q}],
		"unspent_credit":"0.00","journal_reference":"JRN-1"}`,
		part, account, downPaymentLiability, liabilityTestComponent, downPaymentAmount)
}

func allocateDownPaymentPart(t *testing.T, f *planServiceFixture, plan Plan, part PaymentPart) {
	t.Helper()
	consumer := NewPaymentOutcomeConsumer(f.st, f.pack, f.clock, receiptTestSigner(t, f.pack), nil)
	consumeOutcome(t, consumer, outcomeEvent(PaymentAllocatedAction, part.Reference,
		downPaymentAllocatedData(part.Reference, plan.AccountReference)))
}

func assertDownPaymentActivationInstruction(t *testing.T, f *planServiceFixture,
	planRef string,
) {
	t.Helper()
	var state, message string
	err := f.st.QueryRow(t.Context(), `SELECT state, message FROM payments.instruction
		WHERE reference = $1 AND source = $2`, planRef, Source).Scan(&state, &message)
	if err != nil || state != InstructionStateSent || message != PlanActivatedAction {
		t.Fatalf("activation instruction = %q/%q, %v", state, message, err)
	}
	var raw []byte
	err = f.st.QueryRow(t.Context(), `SELECT data FROM payments.outbox
		WHERE subject = $1 AND event_type = $2`,
		planRef, paymentcontract.TypePrefix+PlanActivatedAction).Scan(&raw)
	if err != nil {
		t.Fatalf("activation outbox event: %v", err)
	}
	var payload paymentcontract.PlanActivated
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode activation payload: %v", err)
	}
	if len(payload.CoveredLiabilities) != 1 ||
		payload.CoveredLiabilities[0].LiabilityReference != downPaymentLiability ||
		payload.CoveredLiabilities[0].Amount != downPaymentFinanced {
		t.Fatalf("activation covered = %+v", payload.CoveredLiabilities)
	}
	var capital int64
	for _, item := range payload.Instalments {
		minor, err := planMoneyMinor(item.Capital, f.pack.FractionalDigits)
		if err != nil {
			t.Fatal(err)
		}
		capital += minor
	}
	if capital != 400000 {
		t.Fatalf("activation schedule capital = %d, want 400000", capital)
	}
}

func planInstructionCount(t *testing.T, f *planServiceFixture, planRef, message string) int {
	t.Helper()
	var count int
	err := f.st.QueryRow(t.Context(), `SELECT count(*) FROM payments.instruction
		WHERE reference = $1 AND message = $2`, planRef, message).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func TestPlanApprovalIssuesDownPaymentOrderForPinnedShares(t *testing.T) {
	t.Parallel()
	f, plan := newDownPaymentPlanFixture(t)
	if plan.State != PlanStateAwaitingDownPayment || plan.Revision != 3 {
		t.Fatalf("approved plan = %+v", plan)
	}
	var capital int64
	for _, item := range plan.Schedule {
		minor, err := planMoneyMinor(item.Capital, f.pack.FractionalDigits)
		if err != nil {
			t.Fatal(err)
		}
		capital += minor
	}
	if capital != 400000 {
		t.Fatalf("schedule capital = %d, want 400000", capital)
	}
	order, lines := planDownPaymentOrder(t, f, plan.Reference)
	if order.Kind != PaymentOrderKindComposed || order.State != PaymentOrderStateIssued ||
		order.AmountMinor != 100000 || order.PlanReference != plan.Reference ||
		order.ValidFrom != downPaymentPlanDay || order.ValidUntil != downPaymentPlanUntil ||
		order.AccountReference != plan.AccountReference ||
		order.RegistrationReference != plan.RegistrationReference ||
		order.TaxType != plan.TaxType || order.Currency != plan.Currency {
		t.Fatalf("down payment order = %+v", order)
	}
	policy, ok := f.pack.PaymentOrder(order.Kind)
	if !ok || policy.AmountRule != countrypack.AmountRuleExact {
		t.Fatalf("down payment order policy = %+v, %t", policy, ok)
	}
	if len(lines) != 1 || lines[0].LineNumber != 1 ||
		lines[0].LiabilityReference != downPaymentLiability ||
		lines[0].AmountMinor != 100000 || lines[0].AccountReference != plan.AccountReference ||
		lines[0].RegistrationReference != plan.RegistrationReference ||
		lines[0].TaxType != plan.TaxType || lines[0].Currency != plan.Currency ||
		lines[0].DueDate != "2026-12-01" {
		t.Fatalf("down payment lines = %+v", lines)
	}
	if planOutboxCount(t, f.st, paymentcontract.TypePrefix+PlanActivatedAction, plan.Reference) != 0 ||
		planInstructionCount(t, f, plan.Reference, PlanActivatedAction) != 0 {
		t.Fatal("approval with a down payment sent plan_activated")
	}
}

func TestPlanReadRefusesWhileDownPaymentNotCleared(t *testing.T) {
	t.Parallel()
	f, plan := newDownPaymentPlanFixture(t)
	h := NewPlanHandler(f.svc)
	rec := planServiceHTTP(t, h, planOwner(), http.MethodGet,
		"/api/v1/plans/"+plan.Reference, "")
	assertPlanProblem(t, rec, http.StatusConflict, planStatePointer,
		string(domain.ReasonDownPaymentNotCleared))
	var denied int
	err := f.st.QueryRow(t.Context(), `SELECT count(*) FROM core.audit_record
		WHERE target_kind = 'plan' AND target = $1 AND action = 'refusal'
		AND outcome = 'denied' AND reason = $2`, plan.Reference,
		string(domain.ReasonDownPaymentNotCleared)).Scan(&denied)
	if err != nil || denied != 1 {
		t.Fatalf("denied read audit = %d, %v", denied, err)
	}
}

func TestPlanDownPaymentAllocationActivatesPlanWithFinancedCover(t *testing.T) {
	t.Parallel()
	f, plan := newDownPaymentPlanFixture(t)
	order, _ := planDownPaymentOrder(t, f, plan.Reference)
	cleared := clearDownPaymentPayment(t, f, order.Reference)
	if cleared.State != PaymentStateCleared || len(cleared.Parts) != 1 ||
		cleared.Parts[0].State != PaymentPartStatePending {
		t.Fatalf("cleared payment = %+v", cleared)
	}
	allocateDownPaymentPart(t, f, plan, cleared.Parts[0])
	activating, err := f.svc.Get(t.Context(), planOwner(), "req", plan.Reference)
	if err != nil || activating.State != PlanStateActivating || activating.Revision != 4 {
		t.Fatalf("activating plan = %+v, %v", activating, err)
	}
	assertDownPaymentActivationInstruction(t, f, plan.Reference)
	paid, _ := planDownPaymentOrder(t, f, plan.Reference)
	if paid.State != PaymentOrderStatePaid || paid.Revision != 2 {
		t.Fatalf("paid down payment order = %+v", paid)
	}
	refs := planInstalmentReferences(len(activating.Schedule))
	consumePlanAnswer(t, f, planAnswerEvent(downPaymentBookedEvent, PlanBookedAction,
		plan.Reference, planBookedBody(t, plan.Reference, refs)))
	active, err := f.svc.Get(t.Context(), planOwner(), "req", plan.Reference)
	if err != nil || active.State != PlanStateActive || active.Revision != 5 ||
		len(active.InstalmentLiabilityReferences) != len(refs) {
		t.Fatalf("active plan = %+v, %v", active, err)
	}
}

func TestPlanDownPaymentOrderExpiryLapsesPlan(t *testing.T) {
	t.Parallel()
	f, plan := newDownPaymentPlanFixture(t)
	jobClock := clock.NewFixedClock(time.Date(2027, 1, 15, 12, 0, 0, 0, time.UTC))
	job := OrderExpiry{Store: f.st, Pack: f.pack, Clock: jobClock}
	if err := job.RunDaily(t.Context(), "plan-down-expiry"); err != nil {
		t.Fatalf("expiry run = %v", err)
	}
	lapsed, err := f.svc.Get(t.Context(), planOwner(), "req", plan.Reference)
	if err != nil || lapsed.State != PlanStateLapsed || lapsed.Revision != 4 {
		t.Fatalf("lapsed plan = %+v, %v", lapsed, err)
	}
	order, _ := planDownPaymentOrder(t, f, plan.Reference)
	if order.State != PaymentOrderStateExpired || order.Revision != 2 {
		t.Fatalf("expired down payment order = %+v", order)
	}
	if planOutboxCount(t, f.st, paymentcontract.TypePrefix+PlanActivatedAction, plan.Reference) != 0 ||
		planInstructionCount(t, f, plan.Reference, PlanActivatedAction) != 0 {
		t.Fatal("expired down payment order sent plan_activated")
	}
	var history int
	err = f.st.QueryRow(t.Context(), `SELECT count(*) FROM core.history_record
		WHERE target_kind = 'plan' AND target = $1 AND action = $2`,
		plan.Reference, planActionLapsed).Scan(&history)
	if err != nil || history != 1 {
		t.Fatalf("plan lapsed history = %d, %v", history, err)
	}
}

func TestPlanDownPaymentOrderRejectsInconsistentShares(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	action := planAction{actor: planOwner(), requestID: "req", at: f.clock.Now().UTC()}
	base := planRecord{
		row: storedPlan{Reference: "plan-1", AccountReference: "ACC-1",
			RegistrationReference: "REG-1", TaxType: "vat", Currency: "example",
			FractionalDigits: 2, DownPaymentMinor: 100000},
		covers: []storedPlanCover{{Ordinal: 1, LiabilityReference: downPaymentLiability,
			DueDate: "2026-12-01", AmountMinor: 500000, DownPaymentMinor: 100000}},
	}
	noShares := base
	noShares.covers = []storedPlanCover{{Ordinal: 1, LiabilityReference: downPaymentLiability,
		DueDate: "2026-12-01", AmountMinor: 500000, DownPaymentMinor: 0}}
	mismatch := base
	mismatch.row.DownPaymentMinor = 90000
	for _, tc := range []struct {
		name   string
		record planRecord
		days   int
	}{
		{"no shares", noShares, 30},
		{"total mismatch", mismatch, 30},
		{"invalid validity", base, 0},
	} {
		f.pack.Payments.Plans.DownPaymentDays = tc.days
		err := f.st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			return f.svc.issueDownPaymentOrder(ctx, tx, tc.record, action)
		})
		if err == nil {
			t.Fatalf("%s accepted", tc.name)
		}
	}
}

func TestPlanDownPaymentRefusalReturnsDraftAndKeepsPaymentApplied(t *testing.T) {
	t.Parallel()
	f, plan := newDownPaymentPlanFixture(t)
	order, _ := planDownPaymentOrder(t, f, plan.Reference)
	cleared := clearDownPaymentPayment(t, f, order.Reference)
	allocateDownPaymentPart(t, f, plan, cleared.Parts[0])
	consumePlanAnswer(t, f, planAnswerEvent(downPaymentRefusedEvent,
		accountingcontract.ActionInstructionRefused, plan.Reference,
		planRefusedBody(t, plan.Reference, "plan_cover_changed")))
	draft, err := f.svc.Get(t.Context(), planOwner(), "req", plan.Reference)
	if err != nil || draft.State != PlanStateDraft ||
		draft.RefusalReason != "plan_cover_changed" || draft.Revision != 5 ||
		draft.ApprovedBySystem || draft.DecidedBy != "" {
		t.Fatalf("refused plan = %+v, %v", draft, err)
	}
	var state string
	var allocations, allocationRows int
	err = f.st.QueryRow(t.Context(), `SELECT
		(SELECT state FROM payments.payment_part_outcome WHERE reference = $1),
		(SELECT count(*) FROM payments.payment_part_outcome
			WHERE payment_reference = $2 AND state = 'allocated'),
		(SELECT count(*) FROM payments.payment_part_allocation WHERE payment_reference = $2)`,
		cleared.Parts[0].Reference, cleared.Reference).Scan(&state, &allocations, &allocationRows)
	if err != nil || state != PaymentPartStateAllocated || allocations != 1 || allocationRows != 1 {
		t.Fatalf("payment outcome = %q/%d/%d, %v", state, allocations, allocationRows, err)
	}
	if got := planInstructionCount(t, f, plan.Reference, PlanActivatedAction); got != 1 {
		t.Fatalf("plan activation instruction count = %d, want 1", got)
	}
}
