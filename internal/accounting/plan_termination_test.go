package accounting

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func terminate(penalty string) *paymentcontract.PlanTerminated {
	in := &paymentcontract.PlanTerminated{PlanReference: planReference}
	if penalty != "" {
		in.Penalty = &penalty
	}
	return in
}

func (r *planReplies) expectTerminationRefusal(t *testing.T, err error, reason string) {
	t.Helper()
	if err != nil || len(r.refused) != 1 || r.refused[0].Reason != reason || r.refused[0].Reference != planReference ||
		r.refused[0].Message != planTerminated || len(r.unwound) != 0 {
		t.Fatalf("want refusal %s, got %+v, unwound %+v, %v", reason, r.refused, r.unwound, err)
	}
	r.refused = nil
}

// planBalance is what one chart account holds, debit positive.
func planBalance(t *testing.T, f assessmentFixture, account string) int64 {
	t.Helper()
	var minor int64
	err := f.store.QueryRow(t.Context(), `SELECT coalesce(sum(CASE side WHEN 'debit' THEN amount_minor ELSE -amount_minor END),0)
		FROM ledger_line WHERE ledger_account=$1`, account).Scan(&minor)
	if err != nil {
		t.Fatal(err)
	}
	return minor
}

func TestPlanTerminationAcceleratesTheUnpaidCapital(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixture(t)
	for _, n := range []string{"1", "2", "3", "4"} {
		p.payPlan(t, "PLAN-PAY-"+n, planReference, 1050_00)
	}
	var replies planReplies
	s := replies.activations(p)
	if err := s.Terminate(t.Context(), p.service, "terminate", terminate("")); err != nil || len(replies.refused) != 0 {
		t.Fatalf("terminate = %v, refusals %+v", err, replies.refused)
	}
	checkLiabilityProjection(t, p.store)
	var journal string
	err := p.store.QueryRow(t.Context(), `SELECT j.journal_reference FROM ledger_entry e
		JOIN ledger_journal j ON j.id=e.journal_id WHERE e.kind='plan_capital_reversal'`).Scan(&journal)
	if err != nil || len(replies.unwound) != 1 || replies.unwound[0] != (PlanJournal{PaymentReply: PaymentReply{domain.VersionOne("PlanUnwound")},
		PlanReference: planReference, JournalReference: journal, AcceleratedAmount: "8000.00"}) {
		t.Fatalf("plan_unwound = %+v, journal %q, %v", replies.unwound, journal, err)
	}
	// The unpaid plan interest left both the receivable and the deferred account, and what was earned stays.
	expectPlanInterest(t, p, 0, 4*50_00)
	if got := planBalance(t, p, "1170"); got != 0 {
		t.Fatalf("plan interest receivable = %d", got)
	}
	// Eight instalments are reversed and one liability carries their capital, due and open from today.
	assertQuery(t, p, `SELECT (SELECT count(*) FROM liability WHERE origin='plan' AND settlement='settled')=12
		AND (SELECT count(*) FROM liability WHERE origin='plan' AND revision=2 AND settlement='settled')=12
		AND (SELECT count(*) FROM liability WHERE origin='plan_acceleration' AND origin_reference='PLAN-1'
			AND settlement='open' AND revision=1)=1
		AND (SELECT sum(debit_minor-credit_minor) FROM liability_balance b JOIN liability l ON l.id=b.liability_id
			WHERE l.origin='plan')=0
		AND (SELECT sum(debit_minor) FROM liability_balance b JOIN liability l ON l.id=b.liability_id
			WHERE l.origin='plan_acceleration' AND b.component='TAXLB' AND b.credit_minor=0)=800000
		AND (SELECT count(*) FROM liability_balance b JOIN liability l ON l.id=b.liability_id
			WHERE l.origin='plan_acceleration')=1
		AND (SELECT count(*) FROM liability_due_date d JOIN liability l ON l.id=d.liability_id
			WHERE l.origin='plan_acceleration' AND d.cause='plan_terminated' AND d.due_on=d.statutory_due_on)=1
		AND (SELECT count(*) FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id WHERE e.kind='plan_capital_reversal'
			AND l.side='credit' AND l.component='RPPISTL' AND l.amount_minor=100000)=8
		AND (SELECT count(*) FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id WHERE e.kind='plan_interest_reversal'
			AND l.side='credit' AND l.component='RPPIN' AND l.amount_minor=5000)=8
		AND (SELECT count(DISTINCT journal_id) FROM ledger_entry WHERE kind IN ('plan_capital_reversal','plan_interest_reversal'))=1
		AND (SELECT count(*) FROM ledger_entry WHERE kind IN ('plan_capital_reversal','plan_interest_reversal')
			AND source='`+paymentcontract.Source+`' AND business_reference='PLAN-1')=2
		AND (SELECT count(*) FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id
			WHERE e.kind LIKE 'plan%reversal' AND l.ledger_account LIKE '4%')=0
		AND (SELECT count(*) FROM plan_marker WHERE plan_reference='PLAN-1' AND state='unwound' AND revision=2)=1
		AND (SELECT count(*) FROM accounting.hold WHERE hold_reference='PLAN-1' AND kind='plan' AND state='lifted')=1
		AND NOT EXISTS (SELECT FROM ledger_entry WHERE kind='penalty')`)

	// A second termination finds the plan unwound and posts nothing.
	replies.unwound = nil
	replies.expectTerminationRefusal(t, s.Terminate(t.Context(), p.service, "again", terminate("")), planNotActive)
	assertQuery(t, p, `SELECT (SELECT count(*) FROM ledger_entry WHERE kind='plan_capital_reversal')=1
		AND (SELECT count(*) FROM liability WHERE origin='plan_acceleration')=1`)

	// Statutory charges run on the accelerated liability, and still not on the instalments.
	run, err := StartChargesRun(t.Context(), p.store, p.Clock, p.Pack, "2027-12-31")
	if err != nil {
		t.Fatal(err)
	}
	if done := processChargesRun(t, p, run.ID); done.State != finished || done.Failed != 0 {
		t.Fatalf("charges run = %+v", done)
	}
	assertQuery(t, p, `SELECT EXISTS (SELECT FROM charge c JOIN liability l ON l.id=c.liability_id WHERE l.origin='plan_acceleration')
		AND NOT EXISTS (SELECT FROM charge c JOIN liability l ON l.id=c.liability_id WHERE l.origin='plan')`)
}

func TestPlanTerminationPostsThePenaltyOnTheAcceleratedLiability(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixture(t)
	// The first instalment is part paid: its interest is cleared and 450.00 of its capital.
	p.payPlan(t, "PLAN-PART", planReference, 500_00)
	var replies planReplies
	if err := replies.activations(p).Terminate(t.Context(), p.service, "terminate", terminate("200.00")); err != nil || len(replies.refused) != 0 {
		t.Fatalf("terminate = %v, refusals %+v", err, replies.refused)
	}
	checkLiabilityProjection(t, p.store)
	if len(replies.unwound) != 1 || replies.unwound[0].AcceleratedAmount != "11550.00" {
		t.Fatalf("plan_unwound = %+v", replies.unwound)
	}
	expectPlanInterest(t, p, 0, 50_00)
	assertQuery(t, p, `SELECT (SELECT count(*) FROM ledger_entry WHERE kind='penalty' AND source='urn:civiclevy:accounting'
			AND business_reference='PLAN-1/termination-penalty' AND reason='plan_terminated')=1
		AND (SELECT count(DISTINCT journal_id) FROM ledger_entry WHERE kind IN ('plan_capital_reversal','penalty'))=1
		AND (SELECT count(*) FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id JOIN liability x ON x.id=l.liability_id
			WHERE e.kind='penalty' AND x.origin='plan_acceleration' AND l.component='LRPEN' AND l.side='debit'
			AND l.ledger_account='1140' AND l.amount_minor=20000)=1
		AND (SELECT count(*) FROM ledger_line WHERE ledger_account='4120' AND side='credit' AND amount_minor=20000)=1
		AND (SELECT sum(debit_minor) FROM liability_balance b JOIN liability l ON l.id=b.liability_id
			WHERE l.origin='plan_acceleration' AND b.component='TAXLB')=1155000
		AND (SELECT count(*) FROM liability WHERE origin='plan' AND settlement='settled')=12`)
}

func TestPlanTerminationRefusals(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixture(t)
	var replies planReplies
	s := replies.activations(p)
	ctx := t.Context()
	terminateWith := func(plan, penalty string) error {
		in := terminate(penalty)
		in.PlanReference = plan
		if plan != planReference {
			replies.refused = nil
		}
		return s.Terminate(ctx, p.service, "refused", in)
	}
	err := terminateWith("PLAN-404", "")
	if replies.refused[0].Reference != "PLAN-404" || replies.refused[0].Reason != planUnknown || err != nil {
		t.Fatalf("unknown plan = %+v, %v", replies.refused, err)
	}
	replies.refused = nil
	replies.expectTerminationRefusal(t, terminateWith(planReference, "1.001"), "amount_scale_invalid")
	// An open officer journal for the taxpayer locks the account against the unwind.
	_, err = p.store.Exec(ctx, `INSERT INTO request(kind,taxpayer_reference,office,payload,amount_minor,maker,locks_taxpayer,state)
		VALUES ('refund',$1,'office','{}',1,$2,true,'approved')`, p.Taxpayer, paymentcontract.Source)
	if err != nil {
		t.Fatal(err)
	}
	replies.expectTerminationRefusal(t, terminateWith(planReference, ""), "journal_lock_active")
	assertQuery(t, p, `SELECT NOT EXISTS (SELECT FROM ledger_entry WHERE kind IN ('plan_capital_reversal','plan_interest_reversal','penalty'))
		AND NOT EXISTS (SELECT FROM liability WHERE origin='plan_acceleration')
		AND (SELECT state FROM plan_marker)='active'
		AND (SELECT state FROM accounting.hold WHERE kind='plan')='active'
		AND (SELECT count(*) FROM instruction_refusal WHERE message='plan_terminated')=3
		AND NOT EXISTS (SELECT FROM instruction WHERE message='plan_terminated')`)
}

func TestPlanTerminationRefusesAPlanWithNothingUnpaid(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixture(t)
	p.payPlan(t, "PLAN-ALL", planReference, 12*1050_00)
	var replies planReplies
	replies.expectTerminationRefusal(t, replies.activations(p).Terminate(t.Context(), p.service, "done", terminate("")), planNotActive)
	assertQuery(t, p, `SELECT (SELECT state FROM plan_marker)='active' AND NOT EXISTS (SELECT FROM liability WHERE origin='plan_acceleration')`)
}

func TestPlanTerminationFailsWholeWhenItCannotPostOrPublish(t *testing.T) {
	t.Parallel()
	_, p := planInstalmentFixture(t)
	var replies planReplies
	s := replies.activations(p)
	// A service that cannot post the reversal kinds leaves the plan as it was.
	bare, err := NewService(func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Terminate(t.Context(), bare, "bare", terminate("")); !errors.Is(err, ErrKindUnknown) {
		t.Fatalf("terminate without handlers = %v", err)
	}
	// The reply is part of the same transaction as the journal.
	failure := errors.New("outbox unavailable")
	s.PublishUnwound = func(context.Context, pgx.Tx, string, time.Time, PlanJournal) error { return failure }
	if err := s.Terminate(t.Context(), p.service, "unpublished", terminate("")); !errors.Is(err, failure) {
		t.Fatalf("terminate with a failing publish = %v", err)
	}
	assertQuery(t, p, `SELECT (SELECT state FROM plan_marker)='active' AND NOT EXISTS (SELECT FROM ledger_entry WHERE kind='plan_capital_reversal')
		AND NOT EXISTS (SELECT FROM liability WHERE origin='plan_acceleration')
		AND (SELECT state FROM accounting.hold WHERE kind='plan')='active'`)
}

func TestPlanReceiveRoutesPlanInstructions(t *testing.T) {
	t.Parallel()
	if err := (PlanActivations{}).Receive(t.Context(), nil, "event", &paymentcontract.RefundAmount{}); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("receive of another instruction = %v", err)
	}
	if err := (PlanActivations{}).Receive(t.Context(), nil, "", terminate("")); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("receive of a termination without an event ID = %v", err)
	}
	if err := (PlanActivations{}).Receive(t.Context(), nil, "", &paymentcontract.PlanActivated{}); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("receive of an activation without an event ID = %v", err)
	}
}

func TestPlanTerminationRequiresDeliveryIdentityAndPlan(t *testing.T) {
	t.Parallel()
	if err := (PlanActivations{}).Terminate(t.Context(), nil, "", terminate("")); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("termination without event ID = %v", err)
	}
	if err := (PlanActivations{}).Terminate(t.Context(), nil, "event", nil); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("termination without plan = %v", err)
	}
	if err := (PlanActivations{}).Terminate(t.Context(), nil, "event", &paymentcontract.PlanTerminated{}); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("termination without plan reference = %v", err)
	}
	for _, h := range PlanHandlers() {
		if err := h.Handle(t.Context(), MovementInstruction{Kind: h.Kind}); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Fatalf("%s without a plan = %v", h.Kind, err)
		}
	}
}
