package wiring

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	backfillWireAmountOne   = "1200.00"
	backfillWireAmountTwo   = "250.00"
	backfillWireAmountThree = "75.50"
)

type backfillWireLiability struct {
	reference string
	minor     int64
	amount    string
}

func TestLiabilityBackfillWritesFactsAndOrdersFromLedger(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base, _, _, ledgerStore := openAccountingModuleStores(t)
	fixture := acctest.New(t)
	if err := accounting.LoadChart(ctx, ledgerStore, fixture.Pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	service, err := accountingMovements(ledgerStore, fixture.Clock, fixture.Pack)
	if err != nil {
		t.Fatal(err)
	}
	intake := accounting.HandoffIntake{Pack: fixture.Pack, Clock: fixture.Clock}
	liabilities := []backfillWireLiability{
		{"BACKFILL-1", 120000, backfillWireAmountOne},
		{"BACKFILL-2", 25000, backfillWireAmountTwo},
		{"BACKFILL-3", 7550, backfillWireAmountThree},
	}
	for _, item := range liabilities {
		payload := fixture.Handoff(item.reference, item.minor)
		payload["return_type"] = item.reference
		applyNoticeHandoff(t, ledgerStore, intake, service, payload)
	}
	paymentsStore, err := OpenPaymentsStore(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(paymentsStore.Close)
	if err := paymentsStore.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	job := paymentsmodule.LiabilityBackfill{
		Store: paymentsStore, Pack: fixture.Pack, Clock: fixture.Clock,
		Ledger: NewLedgerFacts(ledgerStore, fixture.Pack), PageSize: 2,
	}
	if err := job.Run(ctx); err != nil {
		t.Fatalf("run liability backfill: %v", err)
	}
	assertBackfillWireRows(t, paymentsStore, liabilities)
}

func assertBackfillWireRows(t *testing.T, paymentsStore *store.Store,
	liabilities []backfillWireLiability,
) {
	t.Helper()
	ctx := t.Context()
	var facts, orders int
	if err := paymentsStore.QueryRow(ctx, `SELECT count(*) FROM payments.liability_fact`).Scan(&facts); err != nil {
		t.Fatal(err)
	}
	if err := paymentsStore.QueryRow(ctx, `SELECT count(*) FROM payments.payment_order`).Scan(&orders); err != nil {
		t.Fatal(err)
	}
	if facts != len(liabilities) || orders != len(liabilities) {
		t.Fatalf("backfilled facts=%d orders=%d, want %d and %d",
			facts, orders, len(liabilities), len(liabilities))
	}
	rows, err := paymentsStore.Query(ctx, `SELECT f.open_by_component->>'TAXLB',
		o.open_by_component->>'TAXLB', o.amount_minor
		FROM payments.liability_fact f
		JOIN payments.payment_order o ON o.liability_reference = f.liability_reference`)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]int64)
	for rows.Next() {
		var factOpen, orderOpen string
		var minor int64
		if err := rows.Scan(&factOpen, &orderOpen, &minor); err != nil {
			t.Fatal(err)
		}
		if factOpen != orderOpen {
			t.Fatalf("fact open %q differs from order open %q", factOpen, orderOpen)
		}
		seen[factOpen] = minor
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, item := range liabilities {
		if seen[item.amount] != item.minor || len(seen) != len(liabilities) {
			t.Fatalf("backfilled open amounts = %v, want %s=%d", seen, item.amount, item.minor)
		}
	}
}
