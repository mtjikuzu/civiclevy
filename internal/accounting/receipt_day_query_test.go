package accounting

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	receiptQueryDay  = "2026-02-16"
	receiptQueryBank = "collections"
)

func TestReceiptQueryNormalization(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		query   ReceiptRange
		want    ReceiptRange
		wantErr bool
	}{
		{
			"trimmed range",
			ReceiptRange{Source: " urn:civiclevy:payments ", BankAccount: " collections ",
				FromOn: " 2026-02-16 ", ToOn: "2026-02-17"},
			ReceiptRange{Source: paymentcontract.Source, BankAccount: "collections",
				FromOn: receiptQueryDay, ToOn: "2026-02-17"},
			false,
		},
		{"single day", ReceiptRange{Source: paymentcontract.Source, BankAccount: "collections",
			FromOn: receiptQueryDay, ToOn: receiptQueryDay},
			ReceiptRange{Source: paymentcontract.Source, BankAccount: "collections",
				FromOn: receiptQueryDay, ToOn: receiptQueryDay}, false},
		{"blank source", ReceiptRange{Source: " ", BankAccount: "collections",
			FromOn: receiptQueryDay, ToOn: receiptQueryDay}, ReceiptRange{}, true},
		{"blank bank", ReceiptRange{Source: paymentcontract.Source, BankAccount: " ",
			FromOn: receiptQueryDay, ToOn: receiptQueryDay}, ReceiptRange{}, true},
		{"bad from", ReceiptRange{Source: paymentcontract.Source, BankAccount: "collections",
			FromOn: "2026-2-16", ToOn: receiptQueryDay}, ReceiptRange{}, true},
		{"bad to", ReceiptRange{Source: paymentcontract.Source, BankAccount: "collections",
			FromOn: receiptQueryDay, ToOn: "2026-02-30"}, ReceiptRange{}, true},
		{"reversed range", ReceiptRange{Source: paymentcontract.Source, BankAccount: "collections",
			FromOn: "2026-02-17", ToOn: receiptQueryDay}, ReceiptRange{}, true},
	}
	for _, tc := range cases {
		got, err := normalizeReceiptRange(tc.query)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("%s = %+v, %v; want %+v, error %t", tc.name, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestReceiptDayNormalization(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		query   ReceiptDay
		want    ReceiptDay
		wantErr bool
	}{
		{
			"valid page",
			ReceiptDay{Source: " " + paymentcontract.Source + " ", BankAccount: " " + receiptQueryBank + " ",
				Day: " " + receiptQueryDay + " ", Cursor: "opaque", Limit: 2},
			ReceiptDay{Source: paymentcontract.Source, BankAccount: receiptQueryBank,
				Day: receiptQueryDay, Cursor: "opaque", Limit: 2},
			false,
		},
		{"missing source", ReceiptDay{BankAccount: receiptQueryBank, Day: receiptQueryDay, Limit: 1},
			ReceiptDay{}, true},
		{"missing bank", ReceiptDay{Source: paymentcontract.Source, Day: receiptQueryDay, Limit: 1},
			ReceiptDay{}, true},
		{"bad day", ReceiptDay{Source: paymentcontract.Source, BankAccount: receiptQueryBank, Day: "16-02-2026", Limit: 1},
			ReceiptDay{}, true},
		{"zero limit", ReceiptDay{Source: paymentcontract.Source, BankAccount: receiptQueryBank,
			Day: receiptQueryDay, Limit: 0}, ReceiptDay{}, true},
	}
	for _, tc := range cases {
		got, err := normalizeReceiptDay(tc.query)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("%s = %+v, %v; want %+v, error %t", tc.name, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestReceiptEvidenceKind(t *testing.T) {
	t.Parallel()
	cases := []struct {
		ledgerKind string
		want       string
		ok         bool
	}{
		{paymentKind, ReceiptEvidenceKindReceipt, true},
		{NonTaxReceiptKind, ReceiptEvidenceKindReceipt, true},
		{paymentReversalKind, ReceiptEvidenceKindReversal, true},
		{nonTaxReceiptReversalKind, ReceiptEvidenceKindReversal, true},
		{refundKind, "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		got, ok := receiptEvidenceKind(tc.ledgerKind)
		if got != tc.want || ok != tc.ok {
			t.Errorf("kind %q = %q, %t; want %q, %t", tc.ledgerKind, got, ok, tc.want, tc.ok)
		}
	}
}

func TestReceiptReferenceCursorRoundTrip(t *testing.T) {
	t.Parallel()
	encoded := encodeReceiptReferenceCursor("PAY-1", paymentReversalKind)
	if encoded == "" || encoded == "PAY-1" {
		t.Fatalf("encoded cursor %q is not opaque", encoded)
	}
	decoded, err := decodeReceiptReferenceCursor(encoded)
	if err != nil || decoded.Reference != "PAY-1" || decoded.Kind != paymentReversalKind {
		t.Fatalf("decoded cursor = %+v, %v", decoded, err)
	}
	empty, err := decodeReceiptReferenceCursor("")
	if err != nil || empty != (receiptReferenceCursor{}) {
		t.Fatalf("empty cursor = %+v, %v", empty, err)
	}
	for _, cursor := range []string{
		"not*base64",
		encodeReceiptReferenceCursor("", paymentKind),
		encodeReceiptReferenceCursor("PAY-1", refundKind),
	} {
		if _, err := decodeReceiptReferenceCursor(cursor); !errors.Is(err, ErrBalanceUnavailable) {
			t.Errorf("cursor %q error = %v", cursor, err)
		}
	}
}

func TestReceiptDayQueriesRejectInvalidInput(t *testing.T) {
	t.Parallel()
	fixtures := acctest.New(t)
	validRange := ReceiptRange{Source: paymentcontract.Source, BankAccount: receiptQueryBank,
		FromOn: receiptQueryDay, ToOn: receiptQueryDay}
	validDay := ReceiptDay{Source: paymentcontract.Source, BankAccount: receiptQueryBank,
		Day: receiptQueryDay, Limit: 10}
	ctx := t.Context()
	badRange := func(change func(*ReceiptRange)) error {
		q := validRange
		change(&q)
		_, err := (ReceiptTotalsQuery{Store: &Store{}, Pack: fixtures.Pack}).ReceiptTotals(ctx, q)
		return err
	}
	badDay := func(change func(*ReceiptDay)) error {
		q := validDay
		change(&q)
		_, err := (ReceiptReferencesQuery{Store: &Store{}, Pack: fixtures.Pack}).ReceiptReferences(ctx, q)
		return err
	}
	cases := []struct {
		name   string
		call   func() error
		target error
	}{
		{"totals missing store", func() error {
			_, err := (ReceiptTotalsQuery{Pack: fixtures.Pack}).ReceiptTotals(ctx, validRange)
			return err
		}, ErrBalanceUnavailable},
		{"totals missing pack", func() error {
			_, err := (ReceiptTotalsQuery{Store: &Store{}}).ReceiptTotals(ctx, validRange)
			return err
		}, ErrBalanceUnavailable},
		{"totals blank source", func() error { return badRange(func(q *ReceiptRange) { q.Source = " " }) }, ErrBalanceUnavailable},
		{"totals invalid day", func() error { return badRange(func(q *ReceiptRange) { q.ToOn = "bad" }) }, ErrBalanceUnavailable},
		{"totals unknown bank", func() error { return badRange(func(q *ReceiptRange) { q.BankAccount = "unknown" }) }, domain.ErrNotFound},
		{"references missing store", func() error {
			_, err := (ReceiptReferencesQuery{Pack: fixtures.Pack}).ReceiptReferences(ctx, validDay)
			return err
		}, ErrBalanceUnavailable},
		{"references missing pack", func() error {
			_, err := (ReceiptReferencesQuery{Store: &Store{}}).ReceiptReferences(ctx, validDay)
			return err
		}, ErrBalanceUnavailable},
		{"references zero limit", func() error { return badDay(func(q *ReceiptDay) { q.Limit = 0 }) }, ErrBalanceUnavailable},
		{"references invalid cursor", func() error { return badDay(func(q *ReceiptDay) { q.Cursor = "not*base64" }) }, ErrBalanceUnavailable},
		{"references unknown bank", func() error { return badDay(func(q *ReceiptDay) { q.BankAccount = "unknown" }) }, domain.ErrNotFound},
	}
	for _, tc := range cases {
		if err := tc.call(); !errors.Is(err, tc.target) {
			t.Errorf("%s = %v, want %v", tc.name, err, tc.target)
		}
	}
}

func TestReceiptDayQueriesReportTotalsAndPagedReferences(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	for _, reference := range []string{"PAY-1", "PAY-2", "PAY-3"} {
		if err := p.pay(t, reference, 10000); err != nil {
			t.Fatal(err)
		}
	}
	verifyDishonour(t, f)
	ctx := t.Context()
	totalsQuery := ReceiptTotalsQuery{Store: p.store, Pack: p.Pack}
	query := ReceiptRange{Source: paymentcontract.Source, BankAccount: receiptQueryBank,
		FromOn: receiptQueryDay, ToOn: receiptQueryDay}
	totals, err := totalsQuery.ReceiptTotals(ctx, query)
	if err != nil || totals.Source != query.Source || totals.BankAccount != query.BankAccount ||
		totals.FromOn != query.FromOn || totals.ToOn != query.ToOn || totals.Currency != p.Pack.Currency ||
		totals.Received != (ReceiptTotal{Count: 3, Sum: "300.00"}) ||
		totals.Reversed != (ReceiptTotal{Count: 1, Sum: "100.00"}) {
		t.Fatalf("totals = %+v, %v", totals, err)
	}
	empty, err := totalsQuery.ReceiptTotals(ctx, ReceiptRange{Source: paymentcontract.Source,
		BankAccount: receiptQueryBank, FromOn: "2026-02-17", ToOn: "2026-02-17"})
	if err != nil || empty.Received != (ReceiptTotal{Sum: "0.00"}) ||
		empty.Reversed != (ReceiptTotal{Sum: "0.00"}) {
		t.Fatalf("empty range totals = %+v, %v", empty, err)
	}
	otherBank, err := totalsQuery.ReceiptTotals(ctx, ReceiptRange{Source: paymentcontract.Source,
		BankAccount: "refunds", FromOn: receiptQueryDay, ToOn: receiptQueryDay})
	if err != nil || otherBank.Received.Count != 0 || otherBank.Reversed.Count != 0 {
		t.Fatalf("other bank totals = %+v, %v", otherBank, err)
	}

	referencesQuery := ReceiptReferencesQuery{Store: p.store, Pack: p.Pack}
	pageQuery := ReceiptDay{Source: paymentcontract.Source, BankAccount: receiptQueryBank,
		Day: receiptQueryDay, Limit: 10}
	want := []ReceiptEvidence{
		{Kind: ReceiptEvidenceKindReceipt, Reference: "PAY-1"},
		{Kind: ReceiptEvidenceKindReversal, Reference: "PAY-1"},
		{Kind: ReceiptEvidenceKindReceipt, Reference: "PAY-2"},
		{Kind: ReceiptEvidenceKindReceipt, Reference: "PAY-3"},
	}
	all, err := referencesQuery.ReceiptReferences(ctx, pageQuery)
	if err != nil || !slices.Equal(all.References, want) || all.NextCursor != "" {
		t.Fatalf("all references = %+v, %v", all, err)
	}
	first, err := referencesQuery.ReceiptReferences(ctx, ReceiptDay{Source: pageQuery.Source,
		BankAccount: pageQuery.BankAccount, Day: pageQuery.Day, Limit: 2})
	if err != nil || !slices.Equal(first.References, want[:2]) || first.NextCursor == "" {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	second, err := referencesQuery.ReceiptReferences(ctx, ReceiptDay{Source: pageQuery.Source,
		BankAccount: pageQuery.BankAccount, Day: pageQuery.Day, Cursor: first.NextCursor, Limit: 2})
	if err != nil || !slices.Equal(second.References, want[2:]) || second.NextCursor != "" {
		t.Fatalf("second page = %+v, %v", second, err)
	}
	none, err := referencesQuery.ReceiptReferences(ctx, ReceiptDay{Source: pageQuery.Source,
		BankAccount: pageQuery.BankAccount, Day: "2026-02-17", Limit: 10})
	if err != nil || len(none.References) != 0 || none.NextCursor != "" {
		t.Fatalf("empty references = %+v, %v", none, err)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := totalsQuery.ReceiptTotals(cancelled, query); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("cancelled totals = %v", err)
	}
	if _, err := referencesQuery.ReceiptReferences(cancelled, pageQuery); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("cancelled references = %v", err)
	}
}
