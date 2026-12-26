package wiring

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// JL6 and JL33 start at the simulated sender and use distinct delivery IDs.
func assertReceiptIntake(t *testing.T, h http.Handler, dispatcher *delivery.Dispatcher, st *store.Store) {
	t.Helper()
	const body = `{"message":"payment_cleared","payment_reference":"PAY-33","amount":"1500.00",
		"currency":"example","value_date":"2026-11-30","channel":"bank_transfer","bank_account":"collections",
		"target":{"registration_reference":"CLREG-0000000000000001","tax_type":"vat","purpose":"tax"}}`
	_, err := st.Exec(t.Context(), `INSERT INTO taxpayer_account
		(registration_reference,taxpayer_reference,tax_type,currency) VALUES ($1,'tp-1','vat','example')`, wiringRegistration)
	if err != nil {
		t.Fatal(err)
	}
	deliverInstruction(t, h, dispatcher, body)
	t.Run("cleared payment grants credit once on the bank value date", func(t *testing.T) {
		deliverInstruction(t, h, dispatcher, body)
		assertAppliedPayment(t, st)
	})
	t.Run("changed amount refuses the reference without posting", func(t *testing.T) {
		deliverInstruction(t, h, dispatcher, strings.Replace(body, "1500.00", "1500.01", 1))
		assertPaymentRefusal(t, st, "PAY-33", "instruction_reference_conflict")
		assertAppliedPayment(t, st)
	})
	next := strings.Replace(body, "PAY-33", "PAY-34", 1)
	t.Run("foreign currency does not consume the payment reference", func(t *testing.T) {
		deliverInstruction(t, h, dispatcher, strings.Replace(next, "example", "other", 1))
		assertPaymentRefusal(t, st, "PAY-34", "currency_not_ledger_currency")
		assertAppliedPayment(t, st)
	})
	t.Run("suspended registration receives a cleared payment", func(t *testing.T) {
		_, err := st.Exec(t.Context(), `INSERT INTO registration_view
			(registration_reference,taxpayer_reference,tax_type,office,registration_status,tax_type_status,registry_revision)
			VALUES ($1,'tp-1','vat','office','suspended','suspended',2)`, wiringRegistration)
		if err != nil {
			t.Fatal(err)
		}
		deliverInstruction(t, h, dispatcher, next)
		assertAccountingOutboxRows(t, st, "account_balance_changed", 2)
		var granted int64
		err = st.QueryRow(t.Context(), `SELECT granted_minor FROM credit_balance b JOIN credit c ON c.id=b.credit_id
			WHERE c.origin_reference='PAY-34'`).Scan(&granted)
		if err != nil || granted != 150000 {
			t.Fatalf("suspended registration credit = %d, %v", granted, err)
		}
	})
}

func assertAppliedPayment(t *testing.T, st *store.Store) {
	t.Helper()
	assertAccountingOutboxRows(t, st, "account_balance_changed", 1)
	var receipts, credits, entries, matched int
	err := st.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM receipt), (SELECT count(*) FROM credit),
		(SELECT count(*) FROM ledger_entry WHERE kind='payment'), count(*)
		FROM receipt r JOIN credit c ON c.id=r.credit_id
		JOIN credit_balance b ON b.credit_id=c.id JOIN ledger_entry e ON e.id=r.entry_id
		JOIN ledger_line l ON l.entry_id=e.id JOIN taxpayer_account a ON a.id=c.account_id
		WHERE r.source=$1 AND r.payment_reference='PAY-33' AND r.amount_minor=150000
		  AND r.value_on='2026-11-30' AND r.channel='bank_transfer' AND r.bank_account='collections'
		  AND r.purpose='tax' AND r.state='applied' AND r.revision=1 AND a.revision=1
		  AND c.origin='payment' AND c.origin_reference=r.payment_reference AND c.effective_on=r.value_on
		  AND b.granted_minor=r.amount_minor AND b.spent_minor=0 AND e.effective_on=r.value_on
		  AND e.source=r.source AND e.business_reference=r.payment_reference AND l.amount_minor=r.amount_minor
		  AND ((l.side='debit' AND l.ledger_account='1010' AND l.bank_account=r.bank_account AND l.account_id IS NULL)
		    OR (l.side='credit' AND l.ledger_account='2100' AND l.credit_id=c.id AND l.account_id=a.id))`,
		payments.Source).Scan(&receipts, &credits, &entries, &matched)
	if err != nil || receipts != 1 || credits != 1 || entries != 1 || matched != 2 {
		t.Fatalf("receipts=%d credits=%d entries=%d matching lines=%d, %v", receipts, credits, entries, matched, err)
	}
}

func assertPaymentRefusal(t *testing.T, st *store.Store, ref, reason string) {
	t.Helper()
	var count int
	err := st.QueryRow(t.Context(), `SELECT count(*) FROM outbox o JOIN instruction_refusal r
		ON r.reference=o.subject AND r.reason=o.data->>'reason'
		WHERE o.event_type='io.civiclevy.accounting.instruction_refused'
		AND r.source=$1 AND r.message='payment_cleared' AND r.reference=$2 AND r.reason=$3
		AND o.data->>'source'=r.source AND o.data->>'message'=r.message AND o.data->>'reference'=r.reference`,
		payments.Source, ref, reason).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("payment %s refusals for %s = %d, %v", ref, reason, count, err)
	}
}
