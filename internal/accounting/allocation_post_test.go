package accounting

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func (f assessmentFixture) pay(t *testing.T, ref string, minor int64) error {
	t.Helper()
	body := handoffJSON(t, f.ClearedPayment(ref, minor))
	return f.service.ReceivePayment(t.Context(), paymentcontract.Source, ref, body)
}

// JL6 starts with a real assessment and only accepts cleared evidence.
func TestPaymentAllocation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, settlement       string
		payment, open, unspent int64
	}{
		{"overpayment stays as credit", "settled", 1_200_000, 0, 200_000},
		{"partial payment preserves due date", "part_settled", 400_000, 600_000, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAssessmentFixture(t)
			payload := f.Handoff("DEBT", 1_000_000)
			debt := f.post(t, payload)
			for range 2 {
				if err := f.pay(t, "CLEARED", tc.payment); err != nil {
					t.Fatal(err)
				}
			}
			var state, due string
			var open, unspent int64
			err := f.store.QueryRow(t.Context(), `SELECT l.settlement,d.due_on::text,
				b.debit_minor-b.credit_minor,c.granted_minor-c.spent_minor
				FROM liability l JOIN liability_balance b ON b.liability_id=l.id
				JOIN liability_due_date d USING (liability_id) CROSS JOIN credit_balance c`).
				Scan(&state, &due, &open, &unspent)
			if err != nil || state != tc.settlement || due != debt.Request.DueDate || open != tc.open || unspent != tc.unspent {
				t.Fatalf("settlement=%s due=%s open=%d unspent=%d, %v", state, due, open, unspent, err)
			}
			checkLiabilityProjection(t, f.store)
			payload[handoffReferenceField] = "DEBT-REDELIVERED"
			if replay := f.post(t, payload); replay.JournalID != debt.JournalID {
				t.Fatalf("settlement changed assessment replay: %+v", replay)
			}
			if _, err := f.apply(t, f.Handoff("NEW", 10)); err == nil {
				t.Fatal("new assessment bypassed the open liability check")
			}
		})
	}
}

func TestConcurrentPaymentsClearEachComponentOnce(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.post(t, f.Handoff("DEBT", 1_000_000))
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, ref := range []string{"PAY-A", "PAY-B"} {
		wg.Go(func() {
			<-start
			if err := f.pay(t, ref, 600_000); err != nil {
				t.Errorf("payment %s: %v", ref, err)
			}
		})
	}
	close(start)
	wg.Wait()
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT l.settlement='settled' AND b.debit_minor=b.credit_minor
		AND (SELECT count(*) FROM receipt)=2 AND l.revision=3
		AND (SELECT array_agg(amount_minor ORDER BY id) FROM allocation)=ARRAY[600000,400000]::bigint[]
		AND (SELECT sum(granted_minor-spent_minor) FROM credit_balance)=200000
		FROM liability l JOIN liability_balance b ON b.liability_id=l.id`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("concurrent payments did not clear exactly the outstanding amount: %v", err)
	}
}

func TestAllocationSplitsComponentsInPackOrder(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	ctx := t.Context()
	f.post(t, f.Handoff("JAN", 10000))
	charges, err := NewService(func(string) bool { return true }, ChargeHandlers(f.Pack, f.Clock)...)
	if err != nil {
		t.Fatal(err)
	}
	err = f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := charges.PostCharge(ctx, tx, ChargeRequest{
			LiabilityReference: "LIAB-1", Component: "INTRES", CoversFrom: "2026-02-01", CoversTo: "2026-02-15",
			Basis: chargeMoney(t, f.Pack, 10000), Due: chargeMoney(t, f.Pack, 300),
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.pay(t, "SPLIT", 500); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = f.store.QueryRow(ctx, `SELECT array_agg(a.component ORDER BY a.id)=ARRAY['INTRES','TAXLB']
		AND array_agg(a.amount_minor ORDER BY a.id)=ARRAY[300,200]::bigint[]
		AND array_agg(cr.ledger_account ORDER BY a.id)=ARRAY['1110','1100']
		AND bool_and(dr.ledger_account='2100' AND e.source=$1 AND e.kind='allocation'
		  AND e.effective_on=r.value_on AND e.journal_id=p.journal_id AND a.policy->'componentOrder'->>0='INTRES'
		  AND l.revision=2 AND l.settlement='part_settled' AND h.next_state=l.settlement)
		FROM allocation a JOIN ledger_entry e ON e.id=a.entry_id
		JOIN receipt r ON r.credit_id=a.credit_id JOIN ledger_entry p ON p.id=r.entry_id
		JOIN ledger_line dr ON dr.entry_id=e.id AND dr.side='debit' AND dr.credit_id=a.credit_id
		  AND dr.amount_minor=a.amount_minor AND dr.component=a.component
		JOIN ledger_line cr ON cr.entry_id=e.id AND cr.side='credit' AND cr.liability_id=a.liability_id
		  AND cr.amount_minor=a.amount_minor AND cr.component=a.component
		JOIN liability l ON l.id=a.liability_id JOIN core.history_record h ON h.target=l.liability_reference
		  AND h.target_revision=l.revision AND h.action=$2`, accountingSource, creditAllocated).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("allocation lines, policy and settlement history = %v, %v", ok, err)
	}
	err = f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "RESET ROLE; DELETE FROM allocation")
		return err
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "P0001" {
		t.Fatalf("allocation not protected by append-only trigger: %v", err)
	}
}

func TestAssessmentCreditSkipsCollectionHoldAndClearsOldestFirst(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	for _, due := range []string{"2026-02-01", "2026-02-03", "2026-02-02"} {
		payload := f.Handoff(due, 500)
		payload["return_type"], payload["due_date"] = due, due
		f.post(t, payload)
	}
	// Seed one collection hold on the first liability in the real hold table.
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "RESET ROLE"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO accounting.hold
			(source, hold_reference, kind, account_id, liability_id, amount_minor,
			 stops_interest, stops_penalty, stops_collection, effective_from, effective_to, state, revision)
			SELECT 'urn:civiclevy:test', 'HOLD-1', 'dispute', l.account_id, l.id, NULL,
				true, true, true, '2026-01-01T00:00:00Z', NULL, 'active', 1
			FROM accounting.liability l WHERE l.origin_reference='2026-02-01'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "SET ROLE civiclevy_accounting_runtime")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	credit := f.Handoff("REFUND", -600)
	f.post(t, credit)
	credit[handoffReferenceField] = "REDELIVERED"
	f.post(t, credit)
	var ok bool
	err = f.store.QueryRow(t.Context(), `SELECT array_agg(l.settlement ORDER BY d.due_on)=ARRAY['open','settled','part_settled']
		AND array_agg(b.credit_minor ORDER BY d.due_on)=ARRAY[0,500,100]::bigint[]
		AND (SELECT count(*) FROM allocation)=2
		FROM liability l JOIN liability_balance b ON b.liability_id=l.id JOIN liability_due_date d USING(liability_id)`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("held and eligible liabilities = %v, %v", ok, err)
	}
}

func TestAllocationFailureRollsBackReceiptAndCredit(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.post(t, f.Handoff("ROLLBACK", 1000))
	err := f.service.DispatchMovement(t.Context(), MovementInstruction{Kind: allocationKind, Source: accountingSource})
	if !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("allocation without a grant = %v", err)
	}
	rules := f.Pack.Accounting.PostingRules
	f.Pack.Accounting.PostingRules = slices.DeleteFunc(slices.Clone(rules), func(r countrypack.PostingRule) bool { return r.Kind == allocationKind })
	const ref = "RETRY"
	if err := f.pay(t, ref, 500); !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("missing allocation posting rule = %v", err)
	}
	var clean bool
	err = f.store.QueryRow(t.Context(), `SELECT NOT EXISTS(SELECT FROM credit) AND NOT EXISTS(SELECT FROM receipt)
		AND (SELECT count(*) FROM ledger_journal)=1 AND (SELECT revision FROM taxpayer_account)=1`).Scan(&clean)
	if err != nil || !clean {
		t.Fatalf("rollback = %v, %v", clean, err)
	}
	f.Pack.Accounting.PostingRules = rules
	if err := f.pay(t, ref, 500); err != nil {
		t.Fatal(err)
	}
}

func TestAllocationSpendsOnlyTranslatedCredit(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.post(t, f.Handoff("FX-DEBT", 200_000))
	payment := f.ClearedPayment("FX-CREDIT", 10_000)
	payment["currency"], payment["value_date"], payment["settled_amount"] = foreignUnit, quoteDay, "1850.02"
	ctx := t.Context()
	if err := f.service.ReceivePayment(ctx, paymentcontract.Source, "priced", handoffJSON(t, payment)); err != nil {
		t.Fatal(err)
	}
	payment["payment_reference"], payment["value_date"] = "FX-SUSPENSE", "2026-12-01"
	if err := f.service.ReceivePayment(ctx, paymentcontract.Source, "unpriced", handoffJSON(t, payment)); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err := f.store.QueryRow(ctx, `SELECT (SELECT count(*) FROM allocation)=1
		AND (SELECT count(*) FROM receipt WHERE state='suspense' AND credit_id IS NULL)=1
		AND a.amount_minor=185000 AND b.debit_minor-b.credit_minor=15000
		AND e.effective_on=r.value_on AND e.journal_id=fx.journal_id
		FROM allocation a JOIN receipt r USING (credit_id)
		JOIN liability_balance b USING (liability_id,component)
		JOIN ledger_entry e ON e.id=a.entry_id
		JOIN ledger_entry fx ON fx.business_reference=r.payment_reference AND fx.kind='fx_difference'`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("only the translated credit should clear debt: %v, %v", ok, err)
	}
}
