package wiring

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestWithRefundLedgerFactsForTestAppliesOption(t *testing.T) {
	t.Parallel()
	facts := &LedgerFacts{}
	config := applyBuildOptions([]BuildOption{WithRefundLedgerFactsForTest(facts)})
	if config.refundLedgerFacts != payments.LedgerFacts(facts) {
		t.Fatalf("refund ledger facts option = %#v, want the supplied port", config.refundLedgerFacts)
	}
}

func TestPaymentsRefundLedgerFactsDefaultsToTheRealAdapter(t *testing.T) {
	t.Parallel()
	facts := buildOptions{accountingStore: &store.Store{}}.paymentsRefundLedgerFacts(&countrypack.Pack{})
	if _, ok := facts.(*LedgerFacts); !ok {
		t.Fatalf("default refund ledger facts = %T, want *LedgerFacts", facts)
	}
}

func TestPaymentsRefundLedgerFactsUsesTheSuppliedPort(t *testing.T) {
	t.Parallel()
	supplied := &LedgerFacts{}
	got := (buildOptions{refundLedgerFacts: supplied}).paymentsRefundLedgerFacts(&countrypack.Pack{})
	if got != payments.LedgerFacts(supplied) {
		t.Fatalf("refund ledger facts = %#v, want the supplied port", got)
	}
}
