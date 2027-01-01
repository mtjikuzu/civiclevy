package accounting

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	dishonourReport      = `{"class":"dishonoured","source_party":"taxpayer"}`
	firstReceiptProblems = "/api/v1/receipts/RCT-1/problem-reports"
	marchDue             = "2026-03-25"
)

func verifyDishonour(t *testing.T, f requestFixture) {
	t.Helper()
	report := problemResult(t, f.call(t, f.maker, firstReceiptProblems, dishonourReport, 200, ""), problemReported)
	path := ProblemPaymentsPath + report.Reference + verificationPath
	p := problemResult(t, f.call(t, checker(firstSigner, officer), path, verifyProblem, 200, ""), problemReversed)
	if p.Revision != 3 || p.AuditReferral {
		t.Fatal(p)
	}
}

func TestDishonourReopensDebtFromOriginalDueDate(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	debt := p.Handoff("DUE-MARCH", 200000)
	debt["due_date"], debt["statutory_due_date"] = marchDue, marchDue
	p.post(t, debt)
	if err := p.pay(t, "BOUNCED", 200000); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, time.April, 20, 12, 0, 0, 0, time.UTC)
	f.service.clock = clock.NewFixedClock(at)
	verifyDishonour(t, f)
	checkReopenedDebt(t, p, "LIAB-1", marchDue, 200000)
	timeline, err := BuildPrincipalTimeline(t.Context(), p.store, p.Pack, "LIAB-1", at)
	if err != nil || len(timeline) != 1 || timeline[0].From != marchDue || timeline[0].Unpaid.MinorUnits() != 200000 {
		t.Fatalf("restored principal = %+v, %v", timeline, err)
	}
	var event accountingEvent[PaymentReversed]
	err = p.store.QueryRow(t.Context(), `SELECT o.envelope FROM accounting.outbox o
		JOIN ledger_journal j ON j.journal_reference=o.data->>'journal_reference'
		JOIN ledger_entry e ON e.journal_id=j.id JOIN receipt r ON r.entry_id=e.reverses_entry_id
		WHERE e.kind='payment_reversal' AND e.source=r.source AND r.state='reversed' AND r.revision=2
		AND o.event_type='io.civiclevy.accounting.payment_reversed'`).Scan(&event)
	if err != nil || event.Subject != "BOUNCED" || event.Data.PaymentReference != event.Subject ||
		event.Revision != 2 || !event.Time.Equal(at) || event.Data.SchemaVersion != 1 ||
		event.Data.Class != "dishonoured" || event.Data.PenaltyAmount != "40.00" {
		t.Fatalf("reversal event = %+v, %v", event, err)
	}
}

func TestDishonourReopensBothLiabilitiesInOneJournal(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	p.targetDebt(t, p.Registration, "FIRST", februaryStart, marchStart, 30000)
	debt := p.Handoff("SECOND", 50000)
	debt["due_date"], debt["statutory_due_date"] = marchDue, marchDue
	p.post(t, debt)
	if err := p.pay(t, "BOTH", 80000); err != nil {
		t.Fatal(err)
	}
	verifyDishonour(t, f)
	checkReopenedDebt(t, p, "LIAB-1", targetDue, 30000)
	checkReopenedDebt(t, p, "LIAB-2", marchDue, 50000)
	var releases int
	err := p.store.QueryRow(t.Context(), `SELECT count(*) FROM ledger_entry e JOIN ledger_entry rev USING(journal_id)
		JOIN allocation a ON a.entry_id=rev.id JOIN allocation orig ON orig.id=a.reverses_allocation_id
		WHERE e.kind='payment_reversal' AND rev.kind='allocation_reversal' AND a.amount_minor=orig.amount_minor`).Scan(&releases)
	if err != nil || releases != 2 {
		t.Fatalf("releases in reversal journal = %d, %v", releases, err)
	}
}

func checkReopenedDebt(t *testing.T, p assessmentFixture, ref, due string, minor int64) {
	t.Helper()
	var ok bool
	err := p.store.QueryRow(t.Context(), `SELECT l.settlement='open' AND b.debit_minor-b.credit_minor=$2
		AND d.due_on=$3::text::date AND r.from_day=d.due_on AND r.done_at IS NULL
		AND o.data->>'settlement'='open' AND o.data->>'due_date'=$3
		FROM liability l JOIN liability_balance b ON b.liability_id=l.id
		JOIN liability_due_date d USING (liability_id) JOIN recalculation r USING (liability_id)
		JOIN taxpayer_account a ON a.id=l.account_id JOIN accounting.outbox o ON o.revision=a.revision
		WHERE o.event_type=$4 AND o.data->>'liability_reference'=$1 AND l.liability_reference=$1`,
		ref, minor, due, settlementEventType).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("%s: expected %d open and queued from %s, %v", ref, minor, due, err)
	}
}

func TestDishonourLeavesRefundedAmountInDebit(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	if err := p.pay(t, "OVERPAID", 10000); err != nil {
		t.Fatal(err)
	}
	recordPriorRefund(t, p)
	verifyDishonour(t, f)
	var ok bool
	err := p.store.QueryRow(t.Context(), `SELECT available_minor=0 AND spent_minor=granted_minor
		AND (SELECT sum(CASE side WHEN 'debit' THEN amount_minor ELSE -amount_minor END)
			 FROM ledger_line WHERE account_id IS NOT NULL AND liability_id IS NULL)=3500
		AND (SELECT debit_minor FROM liability_balance WHERE component='FEE')=2500
		AND NOT EXISTS (SELECT FROM recalculation) FROM credit_balance`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("expected a 35.00 debit plus 25.00 fee with no spendable credit, %v", err)
	}
}

// Seed a posted refund through the same journal and credit projection as a real spend.
func recordPriorRefund(t *testing.T, p assessmentFixture) {
	t.Helper()
	var target postingTarget
	if err := p.store.QueryRow(t.Context(), `SELECT account_id,id FROM credit`).Scan(&target.AccountID, &target.CreditID); err != nil {
		t.Fatal(err)
	}
	amount, err := p.Pack.Money("35.00")
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewService(func(kind string) bool { return kind == reservationPurpose }, MovementHandler{
		Kind: reservationPurpose, Handle: func(context.Context, MovementInstruction) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	poster := journalPoster{service: service, pack: p.Pack, clock: p.Clock}
	err = p.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := poster.postJournal(ctx, tx, journalRequest{Actor: paymentcontract.Source, Entries: []postingEntry{{
			MovementInstruction: MovementInstruction{Kind: reservationPurpose, Source: paymentcontract.Source},
			BusinessReference:   "REF-OVERPAID", EffectiveOn: "2026-02-16",
			Parts: []postingPart{{Amount: amount, Debit: target}},
		}}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDishonourRollsBackAtomicallyAndPreservesOtherPayment(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff("PARTIAL", 10000))
	for _, ref := range []string{"FIRST", "OTHER"} {
		if err := p.pay(t, ref, 5000); err != nil {
			t.Fatal(err)
		}
	}
	report := problemResult(t, f.call(t, f.maker, firstReceiptProblems, dishonourReport, 200, ""), problemReported)
	path := ProblemPaymentsPath + report.Reference
	ctx := t.Context()
	// Fail each write in turn on the same disposable database. A retry must
	// still see the original revision and fully settled debt every time.
	for _, fault := range []struct{ name, block, restore string }{
		{"fee", `ALTER TABLE accounting.liability ADD CONSTRAINT stop_fee CHECK (origin <> 'fee')`,
			`ALTER TABLE accounting.liability DROP CONSTRAINT stop_fee`},
		{"allocation release", `ALTER TABLE accounting.allocation ADD CONSTRAINT stop_release CHECK (reverses_allocation_id IS NULL)`,
			`ALTER TABLE accounting.allocation DROP CONSTRAINT stop_release`},
		{"recalculation", `ALTER TABLE accounting.recalculation ADD CONSTRAINT stop_queue CHECK (false)`,
			`ALTER TABLE accounting.recalculation DROP CONSTRAINT stop_queue`},
		{"receipt", `ALTER TABLE accounting.receipt ADD CONSTRAINT stop_receipt CHECK (state <> 'reversed')`,
			`ALTER TABLE accounting.receipt DROP CONSTRAINT stop_receipt`},
		{"outbox", `ALTER TABLE accounting.outbox ADD CONSTRAINT stop_event CHECK (event_type <> 'io.civiclevy.accounting.payment_reversed')`,
			`ALTER TABLE accounting.outbox DROP CONSTRAINT stop_event`},
		{"problem", `ALTER TABLE accounting.problem_payment ADD CONSTRAINT stop_problem CHECK (state <> 'reversed')`,
			`ALTER TABLE accounting.problem_payment DROP CONSTRAINT stop_problem`},
	} {
		t.Logf("checking rollback on %s failure", fault.name)
		setReversalFault(t, p.store, fault.block)
		checkReversalRollback(t, f, path)
		setReversalFault(t, p.store, fault.restore)
	}
	reviewer := checker(firstSigner, officer)
	var ok bool
	problemResult(t, f.call(t, reviewer, path+verificationPath, verifyProblem, 200, ""), problemReversed)
	err := p.store.QueryRow(ctx, `SELECT settlement='part_settled' AND debit_minor-credit_minor=5000
		FROM liability JOIN liability_balance ON liability_id=id WHERE origin='return'`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("other payment must remain allocated, %v", err)
	}
	var detail ReceiptDetail
	getLedgerResource(t, NewAccountHandler(p.store, p.Pack, p.Clock, nil, projectedOffice), accountOfficer(), "/api/v1/receipts/RCT-1", 200, &detail)
	if detail.State != problemReversed || detail.Allocated != "0.00" || detail.Unspent != "0.00" || len(detail.Allocations) != 2 {
		t.Fatalf("reversed receipt = %+v", detail)
	}
	checkStaleVerifier(t, f, report)
}

func checkStaleVerifier(t *testing.T, f requestFixture, report problemPayment) {
	t.Helper()
	ctx := t.Context()
	instruction := MovementInstruction{Kind: paymentReversalKind, Source: paymentcontract.Source}
	if err := f.service.movements.DispatchMovement(ctx, instruction); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("reversal without verification = %v", err)
	}
	report.State, report.Revision = problemVerified, 2
	err := f.service.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		instruction.paymentReversal = &paymentReversalPosting{tx: tx, problem: report}
		return f.service.movements.DispatchMovement(ctx, instruction)
	})
	if de, ok := errors.AsType[*domain.Error](err); !ok || de.Reason() != "receipt_already_reversed" {
		t.Fatalf("stale verifier = %v", err)
	}
	err = f.service.store.WithTx(ctx, report.markReversed)
	if de, ok := errors.AsType[*domain.Error](err); !ok || de.Reason() != domain.ReasonRevisionConflict {
		t.Fatalf("stale report = %v", err)
	}
}

func setReversalFault(t *testing.T, st *Store, ddl string) {
	t.Helper()
	if _, err := st.Exec(t.Context(), "RESET ROLE; "+ddl+"; SET ROLE civiclevy_accounting_runtime"); err != nil {
		t.Fatal(err)
	}
}

func checkReversalRollback(t *testing.T, f requestFixture, path string) {
	t.Helper()
	f.call(t, checker(firstSigner, officer), path+verificationPath, verifyProblem, 500, "")
	problemResult(t, f.call(t, f.maker, path, "", 200, ""), problemReported)
	var ok bool
	err := f.service.store.QueryRow(t.Context(), `SELECT settlement='settled' AND NOT EXISTS (SELECT FROM recalculation)
		AND NOT EXISTS (SELECT FROM liability WHERE origin='fee')
		AND NOT EXISTS (SELECT FROM receipt WHERE state='reversed')
		AND NOT EXISTS (SELECT FROM allocation WHERE reverses_allocation_id IS NOT NULL)
		AND NOT EXISTS (SELECT FROM accounting.outbox WHERE event_type='io.civiclevy.accounting.payment_reversed')
		AND NOT EXISTS (SELECT FROM ledger_entry WHERE kind='payment_reversal') FROM liability`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("reversal did not roll back: %v", err)
	}
}

func TestDishonourQueuesChargedDebtOnlyOnce(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	latePaymentAssessment(t, p, "CHARGED", recalculationStart)
	p.payValue(t, "PART-PAY", backdatedValueDay, 500000)
	if bringInterest(t, p, latePaymentCharges(t, p), "2026-01-30") == 0 {
		t.Fatal("expected interest on the unpaid principal")
	}
	verifyDishonour(t, f)
	assertQuery(t, p, `SELECT count(*)=1 AND bool_and(cause='payment_reversal'
		AND from_day='2026-01-01' AND done_at IS NULL) FROM recalculation`)
}
