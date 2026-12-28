package accounting

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting/calc"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const (
	planSetOffAmount = "2500.00"
	planSetOffDue    = "2026-01-25"
)

type planInstalmentView struct {
	reference  string
	due        string
	settlement string
	open       int64
}

func planSetOffFixture(t *testing.T) (requestFixture, assessmentFixture) {
	t.Helper()
	f, p := creditReallocationSetup(t)
	postSweepDebt(t, p, sweepDebt{registration: p.Registration, taxpayer: p.Taxpayer, taxType: "vat",
		reference: "PLAN-ARREARS", start: "2025-12-01", end: "2026-01-01", due: planSetOffDue, minor: 10000_00})
	account, _ := accountByRegistration(t, p, p.Registration)
	var replies planReplies
	in := planInstruction(account, openLiabilityReferences(t, p), 10, "1000.00", "0.00")
	if err := replies.activations(p).Activate(t.Context(), p.service, "activate", in); err != nil || len(replies.booked) != 1 {
		t.Fatalf("activate plan = %v, booked %+v, refusals %+v", err, replies.booked, replies.refused)
	}
	p.post(t, p.Handoff(refundGrant, -2500_00))
	return f, p
}

func planSetOffPack(t *testing.T, p assessmentFixture, rule string) *countrypack.Pack {
	t.Helper()
	pack := copyRefundPack(p)
	pack.Accounting.SetOff.PlanInstalments = rule
	return pack
}

func readPlanInstalments(t *testing.T, p assessmentFixture) []planInstalmentView {
	t.Helper()
	rows, err := p.store.Query(t.Context(), `SELECT l.liability_reference,
			(SELECT due_on::text FROM liability_due_date WHERE liability_id=l.id ORDER BY recorded_at DESC,id DESC LIMIT 1),
			l.settlement, coalesce(sum(b.debit_minor-b.credit_minor),0)
		FROM liability l LEFT JOIN liability_balance b ON b.liability_id=l.id
		WHERE l.origin='plan' GROUP BY l.id ORDER BY 2, l.id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var result []planInstalmentView
	for rows.Next() {
		var item planInstalmentView
		if err := rows.Scan(&item.reference, &item.due, &item.settlement, &item.open); err != nil {
			t.Fatal(err)
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestRefundSetOffReachesActivePlanTail(t *testing.T) {
	t.Parallel()
	f, p := planSetOffFixture(t)
	before := readPlanInstalments(t, p)
	if len(before) != 10 {
		t.Fatalf("plan instalments = %d", len(before))
	}
	pack := planSetOffPack(t, p, calc.SetOffPlanInstalmentsTailFirst)
	var replies refundReplies
	s := replies.receiver(f.service)
	s.Pack = pack
	in := reserveRefundForSetOff(t, p, s, planSetOffAmount)
	child, err := s.Approve(t.Context(), p.service, approvalEvent, in)
	if err != nil || child == "" {
		t.Fatalf("set-off child = %q, %v, refusals %+v", child, err, replies.refused)
	}
	ready := assertReady(t, replies, "0.00", 3)
	want := []struct {
		index  int
		amount string
	}{{9, "1000.00"}, {8, "1000.00"}, {7, "500.00"}}
	for i, item := range want {
		got := ready.SetOffs[i]
		if got.LiabilityReference != before[item.index].reference || got.Amount != item.amount {
			t.Fatalf("set-off %d = %+v, want %s %s", i, got, before[item.index].reference, item.amount)
		}
	}
	assertPlanTailAfterSetOff(t, p, before)
}

func assertPlanTailAfterSetOff(t *testing.T, p assessmentFixture, before []planInstalmentView) {
	t.Helper()
	after := readPlanInstalments(t, p)
	if len(after) != len(before) {
		t.Fatalf("instalments after set-off = %d", len(after))
	}
	for i, item := range after {
		if item.due != before[i].due {
			t.Fatalf("instalment %d due day = %s, want %s", i+1, item.due, before[i].due)
		}
		wantOpen, wantState := int64(1000_00), "open"
		switch i {
		case len(after) - 1, len(after) - 2:
			wantOpen, wantState = 0, "settled"
		case len(after) - 3:
			wantOpen, wantState = 500_00, "part_settled"
		}
		if item.open != wantOpen || item.settlement != wantState {
			t.Fatalf("instalment %d = %+v, want open %d and %s", i+1, item, wantOpen, wantState)
		}
	}
	var active bool
	err := p.store.QueryRow(t.Context(), `SELECT
		(SELECT state='active' FROM plan_marker WHERE plan_reference=$1) AND
		(SELECT state='active' FROM accounting.hold WHERE kind='plan' AND hold_reference=$1)
		AND NOT EXISTS (SELECT FROM refund_payable)`, planReference).Scan(&active)
	if err != nil || !active {
		t.Fatalf("plan should stay active with an active hold: %v", err)
	}
	checkLiabilityProjection(t, p.store)
}

func TestRefundSetOffLeavesPlanInstalmentsExcluded(t *testing.T) {
	t.Parallel()
	f, p := planSetOffFixture(t)
	before := readPlanInstalments(t, p)
	pack := planSetOffPack(t, p, calc.SetOffPlanInstalmentsExcluded)
	var replies refundReplies
	s := replies.receiver(f.service)
	s.Pack = planSetOffPack(t, p, "unknown")
	in := reserveRefundForSetOff(t, p, s, planSetOffAmount)
	if _, err := s.Approve(t.Context(), p.service, "invalid", in); err == nil {
		t.Fatal("set-off accepted an unknown plan instalment rule")
	}
	s.Pack = pack
	child, err := s.Approve(t.Context(), p.service, approvalEvent, in)
	if err != nil || child != "" {
		t.Fatalf("set-off child = %q, %v, refusals %+v", child, err, replies.refused)
	}
	assertReady(t, replies, planSetOffAmount, 0)
	after := readPlanInstalments(t, p)
	for i, item := range after {
		if item != before[i] {
			t.Fatalf("instalment %d changed: %+v, want %+v", i+1, item, before[i])
		}
	}
	var raised bool
	err = p.store.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM refund_payable
		WHERE refund_reference=$1 AND amount_minor=250000 AND state='raised')
		AND NOT EXISTS (SELECT FROM request WHERE kind='set_off')`, refundReference).Scan(&raised)
	if err != nil || !raised {
		t.Fatalf("excluded plan instalments raised payable = %t, %v", raised, err)
	}
	checkLiabilityProjection(t, p.store)
}
