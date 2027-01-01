package wiring

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/payments"
)

// WithRefundLedgerFactsForTest replaces the ledger facts port the refund
// claim routes read, so a test can hold the port unavailable or empty for one
// attempt and restore it for the next. Production builds use the real adapter.
func WithRefundLedgerFactsForTest(facts payments.LedgerFacts) BuildOption {
	requireTestBinary(testing.Testing(), "ledger facts doubles")
	return func(o *buildOptions) { o.refundLedgerFacts = facts }
}

// paymentsRefundLedgerFacts is the ledger port behind the refund claim routes.
func (o buildOptions) paymentsRefundLedgerFacts(pack *countrypack.Pack) payments.LedgerFacts {
	if o.refundLedgerFacts != nil {
		return o.refundLedgerFacts
	}
	return NewLedgerFacts(o.accountingStore, pack)
}
