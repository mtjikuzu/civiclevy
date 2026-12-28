package accounting

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// planInstalmentFixture books twelve instalments of 1,000.00 capital and
// 50.00 interest over three arrears, with the plan hold on the account.
func planInstalmentFixture(t *testing.T) (requestFixture, assessmentFixture) {
	t.Helper()
	return planInstalmentFixtureWith(t, func(*countrypack.Pack) {})
}

func planInstalmentFixtureWith(t *testing.T, configure func(*countrypack.Pack)) (requestFixture, assessmentFixture) {
	t.Helper()
	f, p := creditReallocationSetupWith(t, configure)
	planDebts(t, p)
	account, _ := accountByRegistration(t, p, p.Registration)
	var replies planReplies
	in := planInstruction(account, openLiabilityReferences(t, p), 12, "1000.00", "50.00")
	if err := replies.activations(p).Activate(t.Context(), p.service, "activate", in); err != nil || len(replies.booked) != 1 {
		t.Fatalf("activate = %v, %+v, refusals %+v", err, replies.booked, replies.refused)
	}
	return f, p
}

func (f assessmentFixture) payPlan(t *testing.T, ref, plan string, minor int64) {
	t.Helper()
	payload := f.ClearedPayment(ref, minor)
	payload["target"].(acctest.Payload)["plan_reference"] = plan
	if err := f.service.ReceivePayment(t.Context(), paymentcontract.Source, ref, handoffJSON(t, payload)); err != nil {
		t.Fatal(err)
	}
	checkLiabilityProjection(t, f.store)
}

// instalmentStates lists each instalment's settlement in due order.
func instalmentStates(t *testing.T, f assessmentFixture) []string {
	t.Helper()
	rows, err := f.store.Query(t.Context(), `SELECT l.settlement FROM liability l
		JOIN liability_due_date d ON d.liability_id=l.id WHERE l.origin='plan' ORDER BY d.due_on`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var states []string
	for rows.Next() {
		var state string
		if err := rows.Scan(&state); err != nil {
			t.Fatal(err)
		}
		states = append(states, state)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return states
}

// planInterest reads what is still deferred and what has been recognised.
func planInterest(t *testing.T, f assessmentFixture) (deferred, recognised int64) {
	t.Helper()
	err := f.store.QueryRow(t.Context(), `SELECT
		coalesce(sum(CASE WHEN ledger_account='2400' THEN CASE side WHEN 'credit' THEN amount_minor ELSE -amount_minor END END),0),
		coalesce(sum(CASE WHEN ledger_account='4110' THEN CASE side WHEN 'credit' THEN amount_minor ELSE -amount_minor END END),0)
		FROM ledger_line`).Scan(&deferred, &recognised)
	if err != nil {
		t.Fatal(err)
	}
	return deferred, recognised
}

func expectPlanInterest(t *testing.T, f assessmentFixture, deferred, recognised int64) {
	t.Helper()
	if gotDeferred, gotRecognised := planInterest(t, f); gotDeferred != deferred || gotRecognised != recognised {
		t.Fatalf("deferred %d, recognised %d; want %d and %d", gotDeferred, gotRecognised, deferred, recognised)
	}
}

func TestPlanPaymentSettlesInstalmentAndRecognisesItsInterest(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixture(t)
	expectPlanInterest(t, p, 12*50_00, 0)
	p.payPlan(t, "PLAN-PAY-1", planReference, 1050_00)
	states := instalmentStates(t, p)
	if states[0] != "settled" || slices.Contains(states[1:], "settled") || slices.Contains(states[1:], "part_settled") {
		t.Fatalf("instalments = %v", states)
	}
	expectPlanInterest(t, p, 11*50_00, 50_00)
	// The payment, its allocation and the recognition are one journal.
	assertQuery(t, p, `SELECT (SELECT count(DISTINCT journal_id) FROM ledger_entry
			WHERE kind IN ('payment','allocation','plan_interest_recognition'))=1
		AND (SELECT count(*) FROM ledger_entry WHERE kind='plan_interest_recognition'
			AND source='urn:civiclevy:accounting' AND business_reference LIKE 'allocation/CR-%/plan-interest')=1
		AND (SELECT earmark_result FROM receipt WHERE payment_reference='PLAN-PAY-1')='earmark_applied'
		AND (SELECT plan_reference FROM receipt WHERE payment_reference='PLAN-PAY-1')='PLAN-1'
		AND (SELECT count(*) FROM allocation)=2
		AND (SELECT count(*) FROM credit_balance WHERE available_minor<>0)=0`)
}

func TestPlanPaymentClearsInstalmentsInDueOrder(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixture(t)
	p.payPlan(t, "PLAN-PART", planReference, 500_00)
	if states := instalmentStates(t, p); states[0] != "part_settled" || states[1] != "open" {
		t.Fatalf("after 500.00 instalments = %v", states)
	}
	// Only the interest that was cleared is recognised.
	expectPlanInterest(t, p, 11*50_00, 50_00)
	// The rest of the first instalment, then the second one's interest and some capital.
	p.payPlan(t, "PLAN-NEXT", planReference, 1200_00)
	if states := instalmentStates(t, p); states[0] != "settled" || states[1] != "part_settled" || states[2] != "open" {
		t.Fatalf("after 1,700.00 instalments = %v", states)
	}
	expectPlanInterest(t, p, 10*50_00, 100_00)
	assertQuery(t, p, `SELECT (SELECT count(*) FROM ledger_entry WHERE kind='plan_interest_recognition')=2
		AND (SELECT coalesce(sum(amount_minor),0) FROM allocation a JOIN liability l ON l.id=a.liability_id
			JOIN liability_due_date d ON d.liability_id=l.id WHERE l.origin='plan' AND d.due_on>'2026-04-01')=0
		AND (SELECT sum(debit_minor-credit_minor) FROM liability_balance WHERE component='RPPISTL')=1040000`)
}

func TestPlanPaymentPrincipalFirstSettlesCapitalBeforeInterest(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixtureWith(t, func(pack *countrypack.Pack) {
		pack.Accounting.Plans.Allocation = countrypack.PlanAllocationPrincipalFirst
	})
	p.payPlan(t, "PLAN-PRINCIPAL", planReference, 2000_00)
	states := instalmentStates(t, p)
	if states[0] != "part_settled" || states[1] != "part_settled" ||
		slices.Contains(states[2:], "settled") || slices.Contains(states[2:], "part_settled") {
		t.Fatalf("instalments = %v", states)
	}
	expectPlanInterest(t, p, 12*50_00, 0)
	assertQuery(t, p, `SELECT (SELECT count(*) FROM allocation)=2
		AND (SELECT count(*) FROM allocation a JOIN liability l ON l.id=a.liability_id
			WHERE l.origin='plan' AND a.component='RPPISTL' AND a.amount_minor=100000)=2
		AND NOT EXISTS (SELECT FROM allocation WHERE component='RPPIN')
		AND NOT EXISTS (SELECT FROM ledger_entry WHERE kind='plan_interest_recognition')
		AND (SELECT count(*) FROM liability l JOIN liability_balance b ON b.liability_id=l.id
			WHERE l.origin='plan' AND b.component='RPPIN' AND b.debit_minor-b.credit_minor=5000)=12`)
}

func TestPlanPaymentForUnknownPlanFallsBackToThePolicy(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixture(t)
	p.payPlan(t, "NO-PLAN", "PLAN-404", 100_00)
	// The plan hold stops the account's ordinary collection, so the money stays credit.
	assertQuery(t, p, `SELECT (SELECT earmark_result FROM receipt WHERE payment_reference='NO-PLAN')='earmark_not_found'
		AND NOT EXISTS (SELECT FROM allocation) AND NOT EXISTS (SELECT FROM ledger_entry WHERE kind='plan_interest_recognition')`)
	expectPlanInterest(t, p, 12*50_00, 0)
}

func TestChargesJobLeavesInstalmentLiabilitiesAlone(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixture(t)
	run, err := StartChargesRun(t.Context(), p.store, p.Clock, p.Pack, "2027-12-31")
	if err != nil {
		t.Fatal(err)
	}
	if done := processChargesRun(t, p, run.ID); done.State != finished || done.Failed != 0 {
		t.Fatalf("charges run = %+v", done)
	}
	assertQuery(t, p, `SELECT NOT EXISTS (SELECT FROM charge c JOIN liability l ON l.id=c.liability_id WHERE l.origin='plan')
		AND NOT EXISTS (SELECT FROM ledger_line WHERE liability_id IN (SELECT id FROM liability WHERE origin='plan')
			AND component NOT IN ('RPPISTL','RPPIN'))`)
}

func TestDishonouredPlanPaymentTakesBackRecognisedInterest(t *testing.T) {
	t.Parallel()
	f, p := planInstalmentFixture(t)
	p.payPlan(t, "PLAN-BOUNCED", planReference, 1050_00)
	expectPlanInterest(t, p, 11*50_00, 50_00)
	verifyDishonour(t, f)
	expectPlanInterest(t, p, 12*50_00, 0)
	checkLiabilityProjection(t, p.store)
	if states := instalmentStates(t, p); states[0] != "open" {
		t.Fatalf("instalments after dishonour = %v", states)
	}
	assertQuery(t, p, `SELECT (SELECT count(*) FROM ledger_entry WHERE kind='plan_interest_recognition_reversal')=1
		AND (SELECT count(DISTINCT journal_id) FROM ledger_entry
			WHERE kind IN ('payment_reversal','allocation_reversal','plan_interest_recognition_reversal'))=1`)
}

func TestReversingAPlanAllocationTakesBackRecognisedInterest(t *testing.T) {
	t.Parallel()
	f, p := planInstalmentFixture(t)
	p.payPlan(t, "PLAN-REVERSED", planReference, 1050_00)
	var journal, business string
	if err := p.store.QueryRow(t.Context(), `SELECT j.journal_reference,e.business_reference FROM ledger_entry e
		JOIN ledger_journal j ON j.id=e.journal_id WHERE e.kind='allocation'`).Scan(&journal, &business); err != nil {
		t.Fatal(err)
	}
	completeReversal(t, f, p.store, journal, business, "26RJ000001")
	expectPlanInterest(t, p, 12*50_00, 0)
	checkLiabilityProjection(t, p.store)
	assertQuery(t, p, `SELECT (SELECT count(*) FROM ledger_entry WHERE kind='plan_interest_recognition_reversal')=1`)
}

func TestPlanAllocationUsesOnlyPlanHoldParameter(t *testing.T) {
	t.Parallel()
	if !strings.Contains(planAllocatableComponents, "h.hold_reference=$7") || planAllocatableComponents == allocatableComponents {
		t.Fatal("the plan's own hold is not exempted from the collection check")
	}
}

func TestRecognitionReversalIsNeverDispatchedAlone(t *testing.T) {
	t.Parallel()
	handler := planRecognitionReversalHandler()
	if handler.Kind != planInterestRecognitionReversalKind ||
		!errors.Is(handler.Handle(t.Context(), MovementInstruction{Kind: handler.Kind}), domain.ErrMalformedPayload) {
		t.Fatalf("handler = %+v", handler)
	}
}
