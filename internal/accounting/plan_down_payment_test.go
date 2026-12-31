package accounting

import (
	"fmt"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func payPlanLiability(t *testing.T, p assessmentFixture, reference, liability string, minor int64) {
	t.Helper()
	payload := p.ClearedPayment(reference, minor)
	target := payload["target"].(acctest.Payload)
	target["liability_reference"] = liability
	if err := p.service.ReceivePayment(t.Context(), paymentcontract.Source, reference,
		handoffJSON(t, payload)); err != nil {
		t.Fatalf("payment %s: %v", reference, err)
	}
}

func singlePlanDebt(t *testing.T, f assessmentFixture) paymentcontract.LiabilityAmount {
	t.Helper()
	postSweepDebt(t, f, sweepDebt{registration: f.Registration, taxpayer: f.Taxpayer,
		taxType: "vat", reference: "ARREARS-1", start: "2025-10-01",
		end: "2025-11-01", due: "2025-11-01", minor: 5000_00})
	covered := openLiabilityReferences(t, f)
	if len(covered) != 1 || covered[0].Amount != "5000.00" {
		t.Fatalf("open liability = %+v", covered)
	}
	return covered[0]
}

func TestPlanActivationAfterDownPaymentRebooksFinancedArrears(t *testing.T) {
	t.Parallel()
	p := newAssessmentFixture(t)
	liability := singlePlanDebt(t, p)
	account, _ := accountByRegistration(t, p, p.Registration)
	payPlanLiability(t, p, "DOWN-PAY", liability.LiabilityReference, 1000_00)
	financed := []paymentcontract.LiabilityAmount{{
		LiabilityReference: liability.LiabilityReference, Amount: "4000.00",
	}}
	var replies planReplies
	in := planInstruction(account, financed, 4, "1000.00", "0.00")
	if err := replies.activations(p).Activate(t.Context(), p.service, "down-activate", in); err != nil ||
		len(replies.booked) != 1 || len(replies.refused) != 0 {
		t.Fatalf("activate = %v, booked %+v, refused %+v", err, replies.booked, replies.refused)
	}
	reference := liability.LiabilityReference
	assertQuery(t, p, fmt.Sprintf(`SELECT
		(SELECT sum(a.amount_minor) FROM allocation a
		 JOIN liability l ON l.id = a.liability_id
		 WHERE l.liability_reference = '%s') = 100000
		AND (SELECT sum(line.amount_minor) FROM ledger_line line
		 JOIN ledger_entry e ON e.id = line.entry_id
		 JOIN liability l ON l.id = line.liability_id
		 WHERE l.liability_reference = '%s' AND e.kind = 'plan_capital'
		   AND line.side = 'credit') = 400000
		AND (SELECT sum(debit_minor) FROM liability_balance WHERE component = 'RPPISTL') = 400000
		AND (SELECT count(*) FROM liability WHERE origin = 'plan' AND settlement = 'open') = 4
		AND (SELECT settlement FROM liability WHERE liability_reference = '%s') = 'settled'
		AND (SELECT count(*) FROM plan_marker WHERE plan_reference = 'PLAN-1') = 1`,
		reference, reference, reference))
	checkLiabilityProjection(t, p.store)
}

func TestPlanActivationRefusesChangedCoverAfterDownPayment(t *testing.T) {
	t.Parallel()
	p := newAssessmentFixture(t)
	liability := singlePlanDebt(t, p)
	account, _ := accountByRegistration(t, p, p.Registration)
	payPlanLiability(t, p, "DOWN-PAY", liability.LiabilityReference, 1000_00)
	payPlanLiability(t, p, "OTHER-POST", liability.LiabilityReference, 500_00)
	covered := []paymentcontract.LiabilityAmount{{
		LiabilityReference: liability.LiabilityReference, Amount: "4000.00",
	}}
	var replies planReplies
	in := planInstruction(account, covered, 4, "1000.00", "0.00")
	replies.expectRefusal(t, replies.activations(p).Activate(t.Context(), p.service, "down-changed", in),
		"plan_cover_changed")
	assertQuery(t, p, `SELECT
		(SELECT sum(a.amount_minor) FROM allocation a
		 JOIN credit c ON c.id = a.credit_id
		 JOIN receipt r ON r.credit_id = c.id
		 WHERE r.payment_reference = 'DOWN-PAY') = 100000
		AND (SELECT debit_minor - credit_minor FROM liability_balance WHERE component = 'TAXLB') = 350000
		AND NOT EXISTS (SELECT FROM plan_marker)
		AND NOT EXISTS (SELECT FROM liability WHERE origin = 'plan')
		AND NOT EXISTS (SELECT FROM ledger_entry WHERE kind = 'plan_capital')`)
}
