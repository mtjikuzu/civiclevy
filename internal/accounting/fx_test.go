package accounting

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	foreignUnit = "foreign"
	quoteDay    = "2026-11-30"
)

func TestForeignReceiptRoundsOnceBeforeComparingSettlement(t *testing.T) {
	t.Parallel()
	pack := acctest.New(t).Pack
	receipt := PaymentCleared{Currency: foreignUnit, Amount: "0.01", ValueDate: quoteDay}
	for _, tc := range []struct {
		rounding, settled  string
		amount, difference int64
		loss               bool
	}{
		{domain.HalfUp, "0.20", 19, 0, false},
		{domain.HalfEven, "0.20", 18, 2, false},
		{domain.HalfEven, "0.16", 18, 2, true},
	} {
		pack.Rounding = tc.rounding
		receipt.SettledAmount = &tc.settled
		v, err := receipt.value(pack)
		if err != nil || v.amount.MinorUnits() != tc.amount || v.difference.MinorUnits() != tc.difference || v.loss != tc.loss {
			t.Fatalf("%+v: got %+v, %v", tc, v, err)
		}
	}
	bad := "1.001"
	receipt.SettledAmount = &bad
	if _, err := receipt.value(pack); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("settlement precision: %v", err)
	}
	receipt.SettledAmount = nil
	tiny, err := domain.ParseDecimal("0.001", 3)
	if err != nil {
		t.Fatal(err)
	}
	pack.Accounting.FX.Rates[foreignUnit][quoteDay] = tiny
	if _, err := receipt.value(pack); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("zero translation: %v", err)
	}
}

func TestForeignReceiptPinsRateAndHoldsUnquotedCash(t *testing.T) {
	t.Parallel()
	var refusal string
	f := newReceiptFixture(t, func(_ context.Context, _ pgx.Tx, _ string, _ time.Time, r InstructionRefused) error {
		refusal = r.Reason
		return nil
	})
	standalone := MovementInstruction{Kind: fxDifferenceKind, Source: accountingSource}
	if err := f.service.DispatchMovement(t.Context(), standalone); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("standalone FX movement: %v", err)
	}
	payment := f.ClearedPayment("bank-fx", 10000)
	payment["currency"] = foreignUnit
	deliver := func(id string) {
		t.Helper()
		if err := f.deliver(t, id, payment); err != nil {
			t.Fatal(err)
		}
	}
	deliver("unquoted")
	if refusal != fxRateMissing {
		t.Fatalf("refusal = %q", refusal)
	}
	payment["value_date"] = quoteDay
	payment["settled_amount"] = "1850.02"
	deliver("gain")
	unidentified := f.ClearedPayment("quoted-unknown", 10000)
	unidentified["currency"], unidentified["value_date"] = foreignUnit, quoteDay
	delete(unidentified, "target")
	if err := f.deliver(t, "quoted", unidentified); err != nil {
		t.Fatal(err)
	}
	delete(f.Pack.Accounting.FX.Rates[foreignUnit], quoteDay)
	deliver("replay")
	payment["payment_reference"] = "held-fx"
	delete(payment, "target")
	deliver("suspense")
	deliver("duplicate")
	var credits, gains, holds, items int
	err := f.st.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM credit),
		(SELECT count(*) FROM ledger_line l JOIN ledger_entry e ON l.entry_id=e.id
		 WHERE e.kind='fx_difference' AND l.amount_minor=2 AND l.ledger_account='4140' AND l.side='credit'),
		(SELECT count(*) FROM receipt WHERE state='suspense' AND credit_id IS NULL AND amount_minor=185002),
		(SELECT count(*) FROM suspense_item i JOIN receipt r ON r.id=i.receipt_id
		 JOIN outbox o ON o.subject=r.payment_reference AND o.data->>'suspense_reference'=i.suspense_reference
		 WHERE o.event_type='io.civiclevy.accounting.payment_held_in_suspense'
		   AND ((r.payment_reference='held-fx' AND i.amount_minor=185002 AND r.fx_rate IS NULL)
		     OR (r.payment_reference='quoted-unknown' AND i.amount_minor=185000 AND r.fx_rate IS NOT NULL)))`).
		Scan(&credits, &gains, &holds, &items)
	if err != nil || credits != 1 || gains != 1 || holds != 1 || items != 2 {
		t.Fatalf("credits=%d gains=%d holds=%d items=%d, %v", credits, gains, holds, items, err)
	}
}
