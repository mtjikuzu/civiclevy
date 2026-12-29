package wiring

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/payments"
)

func TestPaymentsLedgerFactReceiptMapping(t *testing.T) {
	t.Parallel()
	totals := paymentsReceiptTotals(accounting.ReceiptTotals{
		Source: paymentcontract.Source, BankAccount: "collections",
		FromOn: "2026-02-16", ToOn: "2026-02-17", Currency: "example",
		Received: accounting.ReceiptTotal{Count: 3, Sum: "300.00"},
		Reversed: accounting.ReceiptTotal{Count: 1, Sum: "100.00"},
	})
	wantTotals := payments.ReceiptTotals{
		Source: paymentcontract.Source, BankAccount: "collections",
		FromOn: "2026-02-16", ToOn: "2026-02-17", Currency: "example",
		Received: payments.ReceiptTotal{Count: 3, Sum: "300.00"},
		Reversed: payments.ReceiptTotal{Count: 1, Sum: "100.00"},
	}
	if !reflect.DeepEqual(totals, wantTotals) {
		t.Fatalf("totals mapping = %#v, want %#v", totals, wantTotals)
	}
	page := paymentsReceiptReferences(accounting.ReceiptReferencePage{
		References: []accounting.ReceiptEvidence{
			{Kind: accounting.ReceiptEvidenceKindReceipt, Reference: "PAY-1"},
			{Kind: accounting.ReceiptEvidenceKindReversal, Reference: "PAY-1"},
		},
		NextCursor: "next",
	})
	wantPage := payments.ReceiptReferencePage{
		References: []payments.ReceiptEvidenceReference{
			{Kind: payments.ReceiptEvidenceKindReceipt, Reference: "PAY-1"},
			{Kind: payments.ReceiptEvidenceKindReversal, Reference: "PAY-1"},
		},
		NextCursor: "next",
	}
	if !reflect.DeepEqual(page, wantPage) {
		t.Fatalf("reference mapping = %#v, want %#v", page, wantPage)
	}
	empty := paymentsReceiptReferences(accounting.ReceiptReferencePage{})
	if empty.References == nil || len(empty.References) != 0 || empty.NextCursor != "" {
		t.Fatalf("empty reference mapping = %#v", empty)
	}
}

func TestLedgerFactsReceiptQueriesRejectUnavailableInput(t *testing.T) {
	t.Parallel()
	facts := NewLedgerFacts(nil, nil)
	query := payments.ReceiptQuery{Source: paymentcontract.Source, BankAccount: "collections",
		FromOn: "2026-02-16", ToOn: "2026-02-16"}
	day := payments.ReceiptDayQuery{Source: paymentcontract.Source, BankAccount: "collections",
		Day: "2026-02-16", Limit: 10}
	if got, err := facts.ReceiptTotals(t.Context(), query); !errors.Is(err, accounting.ErrBalanceUnavailable) ||
		got != (payments.ReceiptTotals{}) {
		t.Fatalf("totals without store = %+v, %v", got, err)
	}
	if got, err := facts.ReceiptReferences(t.Context(), day); !errors.Is(err, accounting.ErrBalanceUnavailable) ||
		got.References != nil || got.NextCursor != "" {
		t.Fatalf("references without store = %+v, %v", got, err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := facts.ReceiptTotals(cancelled, query); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled totals = %v", err)
	}
	if _, err := facts.ReceiptReferences(cancelled, day); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled references = %v", err)
	}
}

func TestPaymentsLedgerFactsReceiptDayQueries(t *testing.T) {
	t.Parallel()
	fixture, _, service, facts := openPaymentsLedgerFacts(t)
	first := fixture.ClearedPayment("WIRE-PAY-1", 10000)
	day, ok := first["value_date"].(string)
	if !ok || day == "" {
		t.Fatalf("payment value date = %#v", first["value_date"])
	}
	for _, payment := range []acctest.Payload{first, fixture.ClearedPayment("WIRE-PAY-2", 10000)} {
		reference, _ := payment["payment_reference"].(string)
		raw, err := json.Marshal(payment)
		if err != nil {
			t.Fatal(err)
		}
		if err := service.ReceivePayment(t.Context(), paymentcontract.Source, reference, raw); err != nil {
			t.Fatalf("receive payment %s: %v", reference, err)
		}
	}
	totals, err := facts.ReceiptTotals(t.Context(), payments.ReceiptQuery{
		Source: paymentcontract.Source, BankAccount: "collections", FromOn: day, ToOn: day,
	})
	if err != nil || totals.Currency != fixture.Pack.Currency ||
		totals.Received != (payments.ReceiptTotal{Count: 2, Sum: "200.00"}) ||
		totals.Reversed != (payments.ReceiptTotal{Sum: "0.00"}) {
		t.Fatalf("totals = %+v, %v", totals, err)
	}
	query := payments.ReceiptDayQuery{Source: paymentcontract.Source, BankAccount: "collections",
		Day: day, Limit: 1}
	firstPage, err := facts.ReceiptReferences(t.Context(), query)
	if err != nil || len(firstPage.References) != 1 || firstPage.References[0].Kind != payments.ReceiptEvidenceKindReceipt ||
		firstPage.References[0].Reference != "WIRE-PAY-1" || firstPage.NextCursor == "" {
		t.Fatalf("first page = %+v, %v", firstPage, err)
	}
	query.Cursor = firstPage.NextCursor
	secondPage, err := facts.ReceiptReferences(t.Context(), query)
	if err != nil || len(secondPage.References) != 1 || secondPage.References[0].Reference != "WIRE-PAY-2" ||
		secondPage.NextCursor != "" {
		t.Fatalf("second page = %+v, %v", secondPage, err)
	}
}
