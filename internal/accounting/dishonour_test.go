package accounting

import (
	"fmt"
	"strings"
	"testing"
)

func TestDishonourFeeOncePerReceipt(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	for i, minor := range []int64{1200, 124999, 125000, 500000} {
		if err := p.pay(t, fmt.Sprintf("BOUNCE-%d", i), minor); err != nil {
			t.Fatal(err)
		}
	}
	reviewer := checker(firstSigner, officer)
	for i, want := range []int64{1200, 2500, 2500, 10000} {
		ref := fmt.Sprintf("RCT-%d", i+1)
		f.key = ""
		path := "/api/v1/receipts/" + ref + "/problem-reports"
		report := problemResult(t, f.call(t, f.maker, path, dishonourReport, 200, ""), problemReported)
		verify := ProblemPaymentsPath + report.Reference + verificationPath
		f.key = "verify-" + ref
		for range 2 {
			problemResult(t, f.call(t, reviewer, verify, verifyProblem, 200, ""), problemReversed)
		}
		f.key = ""
		problemResult(t, f.call(t, reviewer, verify, `{"decision":"close","reason":"Reconciled","revision":3}`, 200, ""), problemClosed)
		checkDishonourFee(t, p, ref, want)
	}
	if err := p.pay(t, "SETTLE-FEES", 16200); err != nil {
		t.Fatal(err)
	}
	assertQuery(t, p, `SELECT count(*)=4 AND bool_and(settlement='settled') FROM liability WHERE origin='fee'`)
}

func checkDishonourFee(t *testing.T, p assessmentFixture, ref string, want int64) {
	t.Helper()
	var ok bool
	err := p.store.QueryRow(t.Context(), `SELECT count(*)=1 AND bool_and(b.debit_minor=$2 AND b.credit_minor=0
		AND b.component='FEE' AND l.settlement='open' AND e.effective_on=d.due_on
		AND e.business_reference=l.origin_reference AND e.source=$3
		AND (o.data->>'penalty_amount')::numeric*100=$2)
		FROM liability l JOIN liability_balance b ON b.liability_id=l.id
		JOIN liability_due_date d USING(liability_id) JOIN ledger_line line USING(liability_id)
		JOIN ledger_entry e ON e.id=line.entry_id JOIN ledger_journal j ON j.id=e.journal_id
		JOIN accounting.outbox o ON o.data->>'journal_reference'=j.journal_reference
		WHERE l.origin='fee' AND l.origin_reference=$1 AND e.kind='dishonour_penalty'
		AND o.event_type='io.civiclevy.accounting.payment_reversed'`, ref, want, accountingSource).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("%s: expected one fee of %d in reversal journal, %v", ref, want, err)
	}
}

func TestProblemClosureEvidence(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	if err := p.pay(t, "CUSTODY", 1200); err != nil {
		t.Fatal(err)
	}
	reviewer := checker(firstSigner, officer)
	closer := checker("closer", officer)
	for _, class := range []string{"unclaimed", "fraudulent", "dishonoured"} {
		body := fmt.Sprintf(`{"class":%q,"source_party":"authority"}`, class)
		report := problemResult(t, f.call(t, f.maker, firstReceiptProblems, body, 200, ""), problemReported)
		path := ProblemPaymentsPath + report.Reference
		verify := path + verificationPath
		problemResult(t, f.call(t, reviewer, verify, verifyProblem, 200, ""), problemVerified)
		closeBody := `{"decision":"close","reason":"Resolved","revision":2}`
		var evidence string
		if class != "dishonoured" {
			raw := f.call(t, closer, verify, closeBody, 422, "evidence_required")
			if !strings.Contains(raw, "/evidence") {
				t.Fatal(raw)
			}
			evidence = "DOC-7"
			closeBody = `{"decision":"close","reason":"Resolved","revision":2,"evidence":" DOC-7 "}`
		}
		problemResult(t, f.call(t, closer, verify, closeBody, 200, ""), problemClosed)
		saved := problemResult(t, f.call(t, f.maker, path, "", 200, ""), problemClosed)
		if saved.Revision != 3 || saved.AuditReferral || saved.Evidence != evidence || saved.ClosedBy != closer.ID || saved.DecidedBy != reviewer.ID {
			t.Fatal(saved)
		}
		f.call(t, closer, verify, `{"decision":"close","reason":"again","revision":3}`, 409, "invalid_state")
	}
	assertQuery(t, p, `SELECT state='applied' AND NOT EXISTS (SELECT FROM liability)
		AND NOT EXISTS (SELECT FROM ledger_entry WHERE kind IN ('payment_reversal','dishonour_penalty')) FROM receipt`)
}
