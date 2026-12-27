package accounting

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const planReference = "PLAN-1"

type planReplies struct {
	booked  []PlanBooked
	unwound []PlanJournal
	refused []InstructionRefused
}

func (r *planReplies) activations(f assessmentFixture) PlanActivations {
	return PlanActivations{Store: f.store, Pack: f.Pack, Clock: f.Clock,
		PublishBooked: func(_ context.Context, _ pgx.Tx, _ string, _ time.Time, reply PlanBooked) error {
			r.booked = append(r.booked, reply)
			return nil
		},
		PublishUnwound: func(_ context.Context, _ pgx.Tx, _ string, _ time.Time, reply PlanJournal) error {
			r.unwound = append(r.unwound, reply)
			return nil
		},
		PublishRefusal: func(_ context.Context, _ pgx.Tx, _ string, _ time.Time, reply InstructionRefused) error {
			r.refused = append(r.refused, reply)
			return nil
		}}
}

func (r *planReplies) expectRefusal(t *testing.T, err error, reason string) {
	t.Helper()
	if err != nil || len(r.refused) != 1 || r.refused[0].Reason != reason || r.refused[0].Reference != planReference ||
		r.refused[0].Message != planActivated || len(r.booked) != 0 {
		t.Fatalf("want refusal %s, got %+v, booked %+v, %v", reason, r.refused, r.booked, err)
	}
	r.refused = nil
}

// planDebts posts three monthly arrears of 4,000.00 on the fixture's account.
func planDebts(t *testing.T, f assessmentFixture) {
	t.Helper()
	for i, month := range []string{"2025-10-01", "2025-11-01", "2025-12-01"} {
		end := map[string]string{"2025-10-01": "2025-11-01", "2025-11-01": "2025-12-01", "2025-12-01": "2026-01-01"}[month]
		postSweepDebt(t, f, sweepDebt{registration: f.Registration, taxpayer: f.Taxpayer, taxType: "vat",
			reference: "ARREARS-" + strconv.Itoa(i), start: month, end: end, due: end, minor: 4000_00})
	}
}

func openLiabilityReferences(t *testing.T, f assessmentFixture) []paymentcontract.LiabilityAmount {
	t.Helper()
	rows, err := f.store.Query(t.Context(), `SELECT l.liability_reference,
		to_char(sum(b.debit_minor-b.credit_minor)/100.0,'FM999999990.00')
		FROM liability l JOIN liability_balance b ON b.liability_id=l.id
		WHERE l.origin<>'plan' GROUP BY l.id ORDER BY l.id`)
	if err != nil {
		t.Fatal(err)
	}
	covered, err := pgx.CollectRows(rows, pgx.RowToStructByPos[paymentcontract.LiabilityAmount])
	if err != nil {
		t.Fatal(err)
	}
	return covered
}

func planInstruction(account string, covered []paymentcontract.LiabilityAmount, count int, capital, interest string) *paymentcontract.PlanActivated {
	in := &paymentcontract.PlanActivated{PlanReference: planReference, AccountReference: account, CoveredLiabilities: covered}
	due := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for n := 1; n <= count; n++ {
		in.Instalments = append(in.Instalments, paymentcontract.Instalment{Number: n,
			DueDate: due.AddDate(0, n-1, 0).Format(time.DateOnly), Capital: capital, Interest: interest})
	}
	return in
}

func TestPlanActivationRebooksArrearsAsInstalments(t *testing.T) {
	t.Parallel()
	p := newAssessmentFixture(t)
	planDebts(t, p)
	account, _ := accountByRegistration(t, p, p.Registration)
	var replies planReplies
	s := replies.activations(p)
	in := planInstruction(account, openLiabilityReferences(t, p), 12, "1000.00", "25.00")
	revenue := `SELECT coalesce(sum(CASE side WHEN 'credit' THEN amount_minor ELSE -amount_minor END),0)
		FROM ledger_line WHERE ledger_account LIKE '4%'`
	var before, after int64
	if err := p.store.QueryRow(t.Context(), revenue).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := s.Activate(t.Context(), p.service, "activate", in); err != nil || len(replies.refused) != 0 {
		t.Fatalf("activate = %v, refusals %+v", err, replies.refused)
	}
	if err := p.store.QueryRow(t.Context(), revenue).Scan(&after); err != nil || after != before {
		t.Fatalf("tax revenue %d became %d: %v", before, after, err)
	}
	checkLiabilityProjection(t, p.store)
	assertPlanBooked(t, p, replies)
	// A redelivery changes nothing. The same reference with other content is refused.
	if err := s.Activate(t.Context(), p.service, "again", in); err != nil || len(replies.booked) != 1 || len(replies.refused) != 0 {
		t.Fatalf("redelivery = %v, %+v, %+v", err, replies.booked, replies.refused)
	}
	in.Instalments[0].Interest = "26.00"
	replies.booked = nil
	replies.expectRefusal(t, s.Activate(t.Context(), p.service, "changed", in), "instruction_reference_conflict")
	assertQuery(t, p, `SELECT (SELECT count(*) FROM ledger_entry WHERE kind='plan_capital')=1
		AND (SELECT count(*) FROM ledger_entry WHERE kind='plan_interest')=1
		AND (SELECT count(*) FROM plan_marker)=1`)
}

func assertPlanBooked(t *testing.T, p assessmentFixture, replies planReplies) {
	t.Helper()
	if len(replies.booked) != 1 || replies.booked[0].PlanReference != planReference || len(replies.booked[0].InstalmentLiabilityReferences) != 12 {
		t.Fatalf("plan_booked = %+v", replies.booked)
	}
	// The three arrears are settled and each instalment owes its capital and interest, open and due in order.
	assertQuery(t, p, fmt.Sprintf(`SELECT (SELECT count(*) FROM liability WHERE origin<>'plan' AND settlement='settled' AND revision>1)=3
		AND (SELECT count(*) FROM liability WHERE origin='plan' AND origin_reference='PLAN-1' AND settlement='open' AND revision=1)=12
		AND (SELECT array_agg(liability_reference ORDER BY d.due_on) FROM liability l JOIN liability_due_date d ON d.liability_id=l.id
			WHERE l.origin='plan')=%s
		AND (SELECT sum(debit_minor) FROM liability_balance WHERE component='RPPISTL')=1200000
		AND (SELECT count(*) FROM liability_balance WHERE component='RPPISTL' AND debit_minor=100000 AND credit_minor=0)=12
		AND (SELECT count(*) FROM liability_balance WHERE component='RPPIN' AND debit_minor=2500 AND credit_minor=0)=12
		AND (SELECT sum(credit_minor) FROM liability_balance b JOIN liability l ON l.id=b.liability_id
			WHERE l.origin<>'plan' AND component='TAXLB')=1200000
		AND (SELECT sum(debit_minor-credit_minor) FROM liability_balance b JOIN liability l ON l.id=b.liability_id WHERE l.origin<>'plan')=0
		AND (SELECT count(*) FROM ledger_line WHERE ledger_account='2400' AND side='credit' AND amount_minor=2500 AND account_id IS NULL)=12
		AND (SELECT count(DISTINCT e.journal_id) FROM ledger_entry e WHERE e.kind IN ('plan_capital','plan_interest'))=1
		AND (SELECT count(*) FROM ledger_entry WHERE kind IN ('plan_capital','plan_interest') AND source='%s'
			AND business_reference='PLAN-1')=2
		AND (SELECT count(*) FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id WHERE e.kind IN ('plan_capital','plan_interest')
			AND l.ledger_account LIKE '4%%')=0
		AND (SELECT count(*) FROM plan_marker WHERE plan_reference='PLAN-1' AND state='active' AND revision=1)=1
		AND (SELECT count(*) FROM accounting.hold WHERE hold_reference='PLAN-1' AND kind='plan' AND state='active'
			AND liability_id IS NULL AND source='%s' AND stops_collection)=1
		AND (SELECT count(*) FROM instruction WHERE message='plan_activated' AND reference='PLAN-1')=1`,
		quotedReferences(replies.booked[0].InstalmentLiabilityReferences), paymentcontract.Source, paymentcontract.Source))
}

func quotedReferences(references []string) string {
	text := "ARRAY["
	for i, reference := range references {
		if i > 0 {
			text += ","
		}
		text += "'" + reference + "'"
	}
	return text + "]"
}

func TestPlanActivationSplitsCoverAcrossComponents(t *testing.T) {
	t.Parallel()
	p := newAssessmentFixture(t)
	p.deliverHandoff(t, p.lateHandoff("LATE-RETURN", 200000, 1))
	account, _ := accountByRegistration(t, p, p.Registration)
	covered := openLiabilityReferences(t, p)
	if len(covered) != 1 || covered[0].Amount != "2100.00" {
		t.Fatalf("late return open = %+v", covered)
	}
	var replies planReplies
	in := planInstruction(account, covered, 3, "700.00", "0.00")
	if err := replies.activations(p).Activate(t.Context(), p.service, "activate", in); err != nil || len(replies.booked) != 1 {
		t.Fatalf("activate = %v, %+v, refusals %+v", err, replies.booked, replies.refused)
	}
	checkLiabilityProjection(t, p.store)
	// Tax and the penalty each leave their own receivable, and plan capital lands on one account.
	assertQuery(t, p, `SELECT (SELECT sum(amount_minor) FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id
			WHERE e.kind='plan_capital' AND l.side='credit' AND l.ledger_account='1100' AND l.component='TAXLB')=200000
		AND (SELECT sum(amount_minor) FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id
			WHERE e.kind='plan_capital' AND l.side='credit' AND l.ledger_account='1130' AND l.component='LFPEN')=10000
		AND (SELECT sum(amount_minor) FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id
			WHERE e.kind='plan_capital' AND l.side='debit' AND l.ledger_account='1160' AND l.component='RPPISTL')=210000
		AND (SELECT count(*) FROM liability WHERE origin='plan' AND settlement='open')=3
		AND NOT EXISTS (SELECT FROM ledger_entry WHERE kind='plan_interest')
		AND (SELECT settlement FROM liability WHERE origin<>'plan')='settled'`)
}

func TestPlanActivationRefusals(t *testing.T) {
	t.Parallel()
	p := newAssessmentFixture(t)
	planDebts(t, p)
	account, _ := accountByRegistration(t, p, p.Registration)
	var replies planReplies
	s := replies.activations(p)
	ctx := t.Context()
	covered := openLiabilityReferences(t, p)
	activate := func(in *paymentcontract.PlanActivated) error { return s.Activate(ctx, p.service, "refused", in) }

	replies.expectRefusal(t, activate(planInstruction(account, covered, 12, "999.99", "0.00")), "plan_schedule_unbalanced")
	replies.expectRefusal(t, activate(planInstruction("UNKNOWN", covered, 12, "1000.00", "0.00")), "account_unknown")
	replies.expectRefusal(t, activate(planInstruction(account, covered, 12, "1000.001", "0.00")), "amount_scale_invalid")
	other := append([]paymentcontract.LiabilityAmount{{LiabilityReference: "LIAB-999999", Amount: "4000.00"}}, covered[1:]...)
	replies.expectRefusal(t, activate(planInstruction(account, other, 12, "1000.00", "0.00")), "liability_unknown")
	// A covered amount above what is open, or against an instalment, is no longer a debt the plan can re-book.
	more := append([]paymentcontract.LiabilityAmount{{LiabilityReference: covered[0].LiabilityReference, Amount: "4000.01"}}, covered[1:]...)
	replies.expectRefusal(t, activate(planInstruction(account, more, 1, "12000.01", "0.00")), "plan_cover_changed")

	// The oldest arrear is paid after the plan was drawn up.
	p.post(t, p.Handoff("PAID-SINCE", -4000_00))
	replies.expectRefusal(t, activate(planInstruction(account, covered, 12, "1000.00", "0.00")), "plan_cover_changed")

	// An open officer journal for the taxpayer locks the account against the plan.
	_, err := p.store.Exec(ctx, `INSERT INTO request(kind,taxpayer_reference,office,payload,amount_minor,maker,locks_taxpayer,state)
		VALUES ('refund',$1,'office','{}',1,$2,true,'approved')`, p.Taxpayer, paymentcontract.Source)
	if err != nil {
		t.Fatal(err)
	}
	replies.expectRefusal(t, activate(planInstruction(account, covered, 12, "1000.00", "0.00")), "journal_lock_active")
	assertQuery(t, p, `SELECT NOT EXISTS (SELECT FROM plan_marker) AND NOT EXISTS (SELECT FROM liability WHERE origin='plan')
		AND NOT EXISTS (SELECT FROM ledger_entry WHERE kind IN ('plan_capital','plan_interest'))
		AND NOT EXISTS (SELECT FROM accounting.hold WHERE kind='plan') AND NOT EXISTS (SELECT FROM instruction WHERE message='plan_activated')
		AND (SELECT count(*) FROM instruction_refusal WHERE message='plan_activated')=7`)
}

func TestPlanActivationRejectsMalformedSchedules(t *testing.T) {
	t.Parallel()
	pack := &countrypack.Pack{FractionalDigits: 2}
	covered := []paymentcontract.LiabilityAmount{{LiabilityReference: "A", Amount: "20.00"}}
	cases := map[string]func(*paymentcontract.PlanActivated){
		"gap in numbers":   func(in *paymentcontract.PlanActivated) { in.Instalments[1].Number = 3 },
		"repeated number":  func(in *paymentcontract.PlanActivated) { in.Instalments[1].Number = 1 },
		"same due day":     func(in *paymentcontract.PlanActivated) { in.Instalments[1].DueDate = in.Instalments[0].DueDate },
		"due out of order": func(in *paymentcontract.PlanActivated) { in.Instalments[0].DueDate = "2027-01-01" },
		"cover repeated": func(in *paymentcontract.PlanActivated) {
			in.CoveredLiabilities = append(in.CoveredLiabilities, in.CoveredLiabilities[0])
		},
	}
	for name, change := range cases {
		in := planInstruction("ACC", covered, 2, "10.00", "1.00")
		change(in)
		if _, reason, err := parsePlan(pack, in); !errors.Is(err, domain.ErrMalformedPayload) || reason != "" {
			t.Errorf("%s = %q, %v", name, reason, err)
		}
	}
	// Instalments given out of order are read in number order.
	in := planInstruction("ACC", covered, 2, "10.00", "1.00")
	in.Instalments[0], in.Instalments[1] = in.Instalments[1], in.Instalments[0]
	req, reason, err := parsePlan(pack, in)
	if err != nil || reason != "" || req.Instalments[0].Number != 1 || req.Instalments[1].Capital != 1000 {
		t.Fatalf("shuffled schedule = %+v, %q, %v", req, reason, err)
	}
	if got, capital := req.totals(); got != 2000 || capital != 2000 {
		t.Fatalf("totals = %d, %d", got, capital)
	}
	in.Instalments[1].Interest = "0.001"
	if _, reason, err := parsePlan(pack, in); reason != "amount_scale_invalid" || err != nil {
		t.Fatalf("interest scale = %q, %v", reason, err)
	}
}

func TestPlanActivationRequiresDeliveryIdentityAndPlan(t *testing.T) {
	t.Parallel()
	in := planInstruction("ACC", []paymentcontract.LiabilityAmount{{LiabilityReference: "A", Amount: "1"}}, 1, "1", "0")
	if err := (PlanActivations{}).Activate(t.Context(), nil, "", in); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("activation without event ID = %v", err)
	}
	if err := (PlanActivations{}).Activate(t.Context(), nil, "event", nil); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("activation without plan = %v", err)
	}
	handlers := PlanHandlers()
	if len(handlers) != 5 {
		t.Fatalf("plan handlers = %+v", handlers)
	}
	for _, h := range handlers {
		if err := h.Handle(t.Context(), MovementInstruction{Kind: h.Kind}); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Fatalf("%s without a plan = %v", h.Kind, err)
		}
	}
}
