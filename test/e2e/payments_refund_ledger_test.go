package e2e

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
)

func refundLedger(t *testing.T, a *app, refundReference string) accounting.RefundLedger {
	t.Helper()
	ledger, err := (accounting.RefundLedgerQuery{Store: a.accountingStore, Pack: a.pack}).
		RefundLedger(t.Context(), refundReference)
	if err != nil {
		t.Fatalf("read refund ledger %s: %v", refundReference, err)
	}
	return ledger
}
