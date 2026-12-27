package accounting

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const paymentAllocatedEventType = "io.civiclevy.accounting.payment_allocated"

func TestPaymentPublishesAllocatedEventAndTwoSettlementChanges(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	first := f.Handoff("JAN", 30000)
	first["period_start"], first["period_end"] = "2026-01-01", "2026-02-01"
	first["due_date"], first["statutory_due_date"] = "2026-01-10", "2026-01-10"
	f.post(t, first)
	second := f.Handoff("DEC", 50000)
	second["period_start"], second["period_end"] = "2025-12-01", "2026-01-01"
	second["due_date"], second["statutory_due_date"] = "2026-01-20", "2026-01-20"
	f.post(t, second)
	if err := f.pay(t, "PAY-SPLIT", 60000); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	var count int
	var accountReference, journalReference string
	var recorded time.Time
	err := f.store.QueryRow(ctx, `SELECT (SELECT count(*) FROM accounting.outbox WHERE event_type=$1),
		a.account_reference, j.journal_reference, j.recorded_at
		FROM receipt r JOIN credit c ON c.id=r.credit_id
		JOIN taxpayer_account a ON a.id=c.account_id
		JOIN ledger_entry e ON e.id=r.entry_id JOIN ledger_journal j ON j.id=e.journal_id
		WHERE r.payment_reference='PAY-SPLIT'`, paymentAllocatedEventType).
		Scan(&count, &accountReference, &journalReference, &recorded)
	if err != nil || count != 1 {
		t.Fatalf("payment_allocated count = %d, %v", count, err)
	}
	var event accountingEvent[PaymentAllocated]
	if err := f.store.QueryRow(ctx, `SELECT envelope FROM accounting.outbox WHERE event_type=$1`,
		paymentAllocatedEventType).Scan(&event); err != nil {
		t.Fatal(err)
	}
	wantAllocations := []PaymentAllocation{
		{LiabilityReference: "LIAB-1", Component: "TAXLB", Amount: "300.00"},
		{LiabilityReference: "LIAB-2", Component: "TAXLB", Amount: "300.00"},
	}
	if event.SpecVersion != cloudEventsVersion || event.Source != accountingSource ||
		event.Type != paymentAllocatedEventType || event.ID != "payment-allocated:PAY-SPLIT" ||
		event.Subject != "PAY-SPLIT" || event.Revision != 1 || event.Sequence <= 0 ||
		!event.Time.Equal(recorded) || event.Data.SchemaID != "PaymentAllocated" ||
		event.Data.SchemaVersion != 1 || event.Data.PaymentReference != "PAY-SPLIT" ||
		event.Data.AccountReference != accountReference || event.Data.UnspentCredit != "0.00" ||
		event.Data.JournalReference != journalReference || !slices.Equal(event.Data.Allocations, wantAllocations) {
		t.Fatalf("payment_allocated event = %+v, want allocations %+v", event, wantAllocations)
	}
	rows, err := f.store.Query(ctx, `SELECT data->>'liability_reference', data->>'settlement',
		data->'open_by_component'->>'TAXLB' FROM accounting.outbox
		WHERE event_type=$1 AND revision=(SELECT revision FROM taxpayer_account WHERE account_reference=$2)
		ORDER BY data->>'liability_reference'`, settlementEventType, accountReference)
	if err != nil {
		t.Fatal(err)
	}
	var settlements []string
	var liability, settlement, open string
	_, err = pgx.ForEachRow(rows, []any{&liability, &settlement, &open}, func() error {
		settlements = append(settlements, liability+":"+settlement+":"+open)
		liability, settlement, open = "", "", ""
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(settlements, []string{"LIAB-1:settled:0.00", "LIAB-2:part_settled:200.00"}) {
		t.Fatalf("payment settlement events = %v", settlements)
	}
}

func TestPaymentAllocatedWithoutOpenDebtKeepsAllCredit(t *testing.T) {
	t.Parallel()
	f := newReceiptFixture(t, nil)
	if err := f.deliver(t, "free", f.ClearedPayment("PAY-FREE", 10000)); err != nil {
		t.Fatal(err)
	}
	var event accountingEvent[PaymentAllocated]
	err := f.st.QueryRow(t.Context(), `SELECT envelope FROM accounting.outbox WHERE event_type=$1`,
		paymentAllocatedEventType).Scan(&event)
	if err != nil || event.Subject != "PAY-FREE" || event.Data.PaymentReference != "PAY-FREE" ||
		event.Data.AccountReference != "ACC-1" || event.Data.UnspentCredit != "100.00" ||
		len(event.Data.Allocations) != 0 || event.Data.Allocations == nil {
		t.Fatalf("free payment event = %+v, %v", event, err)
	}
}

func TestPaymentAllocatedMissingReceiptReturnsError(t *testing.T) {
	t.Parallel()
	f := newReceiptFixture(t, nil)
	err := f.st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return publishPaymentAllocated(ctx, tx, postedJournal{ID: 1, Reference: "JRN-1"}, 404, f.Pack)
	})
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("missing receipt error = %v", err)
	}
}
