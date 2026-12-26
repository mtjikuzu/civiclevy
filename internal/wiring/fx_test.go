package wiring

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// JL28 exercises the simulated sender, dispatcher and the committed ledger.
func assertFXReceipts(t *testing.T, h http.Handler, dispatcher *delivery.Dispatcher, st *store.Store) {
	t.Helper()
	send := func(ref, day, settled string) {
		t.Helper()
		if settled != "" {
			settled = fmt.Sprintf(`,"settled_amount":%q`, settled)
		}
		deliverInstruction(t, h, dispatcher, fmt.Sprintf(`{"message":"payment_cleared","payment_reference":%q,
			"currency":"foreign","amount":"100.00","value_date":%q,"channel":"bank_transfer","bank_account":"collections",
			"target":{"registration_reference":%q,"tax_type":"vat"}%s}`, ref, day, wiringRegistration, settled))
	}
	const quoted, settled = "2026-11-30", "1840.00"
	send("FX-credit", quoted, "")
	send("FX-loss", quoted, settled)
	send("FX-loss", quoted, settled)
	send("FX-held", "2026-12-01", settled)
	var credited, losses, held int
	err := st.QueryRow(t.Context(), `SELECT count(*) FROM receipt r
		JOIN credit_balance b ON b.credit_id=r.credit_id JOIN ledger_entry e ON e.id=r.entry_id
		WHERE r.payment_reference IN ('FX-credit','FX-loss') AND r.amount_minor=185000 AND b.granted_minor=r.amount_minor
		AND e.currency='example' AND r.original_currency='foreign' AND r.original_amount='100.00' AND r.fx_rate='18.50'`).Scan(&credited)
	if err != nil || credited != 2 {
		t.Fatalf("translated credits = %d, %v", credited, err)
	}
	err = st.QueryRow(t.Context(), `SELECT count(*) FROM ledger_entry e JOIN ledger_line l ON l.entry_id=e.id
		JOIN ledger_entry p ON p.journal_id=e.journal_id AND p.kind='payment'
		WHERE e.kind='fx_difference' AND e.source='urn:civiclevy:accounting' AND p.business_reference='FX-loss'
		AND e.effective_on=p.effective_on AND e.currency='example' AND l.amount_minor=1000 AND l.account_id IS NULL
		AND ((l.side='debit' AND l.ledger_account='5150') OR (l.side='credit' AND l.ledger_account='1010'))`).Scan(&losses)
	if err != nil || losses != 2 {
		t.Fatalf("exchange loss lines = %d, %v", losses, err)
	}
	err = st.QueryRow(t.Context(), `SELECT count(*) FROM receipt r JOIN ledger_entry e ON e.id=r.entry_id
		JOIN ledger_line l ON l.entry_id=e.id WHERE r.payment_reference='FX-held' AND r.state='suspense'
		AND r.credit_id IS NULL AND r.fx_rate IS NULL AND r.original_amount='100.00' AND r.original_currency='foreign'
		AND e.reason='fx_rate_missing' AND l.amount_minor=184000 AND l.side='credit' AND l.ledger_account='2200'`).Scan(&held)
	if err != nil || held != 1 {
		t.Fatalf("settled amount in suspense = %d, %v", held, err)
	}
}
