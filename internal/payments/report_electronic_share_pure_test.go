package payments

import (
	"context"
	"errors"
	"math"
	"strconv"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	electronicShareTestDay     = "2026-01-31"
	electronicShareTestAccount = "collections"
	electronicShareWalletCode  = "wallet"
	electronicShareUnknownCode = "coupon"
	electronicShareBrokenCode  = "broken"
	electronicShareMissingAcct = "missing"
	electronicShareReversalA2  = "payment-a-2"
	electronicShareReversalB1  = "payment-b-1"
	electronicShareNextCursor  = "next"
)

func electronicShareTestPack() *countrypack.Pack {
	return &countrypack.Pack{
		Timezone:         "UTC",
		Currency:         "example",
		FractionalDigits: 2,
		Payments: countrypack.PaymentsPolicy{Channels: []countrypack.PaymentChannel{
			{Code: countrypack.PaymentChannelBankTransfer, Kind: countrypack.PaymentChannelBankTransfer},
			{Code: electronicShareWalletCode, Kind: countrypack.PaymentChannelMobileMoney},
			{Code: countrypack.PaymentChannelCash, Kind: countrypack.PaymentChannelCash},
		}},
	}
}

type electronicShareLedger struct {
	LedgerFacts
	pages  map[string]ReceiptReferencePage
	errors map[string]error
	calls  []ReceiptDayQuery
}

func (l *electronicShareLedger) ReceiptReferences(_ context.Context,
	query ReceiptDayQuery,
) (ReceiptReferencePage, error) {
	l.calls = append(l.calls, query)
	if err, ok := l.errors[query.BankAccount]; ok {
		return ReceiptReferencePage{}, err
	}
	return l.pages[query.BankAccount+"|"+query.Cursor], nil
}

func TestBuildElectronicShareRowsEqualValueShare(t *testing.T) {
	t.Parallel()
	pack := electronicShareTestPack()
	payments := make([]electronicSharePayment, 0, 100)
	for i := 0; i < 90; i++ {
		payments = append(payments, electronicSharePayment{
			Reference: "bank-" + strconv.Itoa(i),
			Channel:   countrypack.PaymentChannelBankTransfer, AmountMinor: 1000,
		})
	}
	for i := 0; i < 10; i++ {
		payments = append(payments, electronicSharePayment{
			Reference: "cash-" + strconv.Itoa(i),
			Channel:   countrypack.PaymentChannelCash, AmountMinor: 1000,
		})
	}
	rows, err := buildElectronicShareRows(pack, electronicShareTestDay, payments, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	wantBank := electronicShareRow{
		Period: electronicShareTestDay, ChannelKind: countrypack.PaymentChannelBankTransfer,
		Electronic: true, Count: 90, Value: "900.00",
		ShareCount: "0.9", ShareValue: "0.9",
		ElectronicShareCount: "0.9", ElectronicShareValue: "0.9",
	}
	if rows[0] != wantBank {
		t.Fatalf("bank row = %+v, want %+v", rows[0], wantBank)
	}
	wantCash := electronicShareRow{
		Period: electronicShareTestDay, ChannelKind: countrypack.PaymentChannelCash,
		Electronic: false, Count: 10, Value: "100.00",
		ShareCount: "0.1", ShareValue: "0.1",
		ElectronicShareCount: "0.9", ElectronicShareValue: "0.9",
	}
	if rows[1] != wantCash {
		t.Fatalf("cash row = %+v, want %+v", rows[1], wantCash)
	}
}

func TestBuildElectronicShareRowsClassifiesKindsAndAliases(t *testing.T) {
	t.Parallel()
	pack := electronicShareTestPack()
	payments := []electronicSharePayment{
		{Reference: "a", Channel: electronicShareWalletCode, AmountMinor: 300},
		{Reference: "b", Channel: countrypack.PaymentChannelCheque, AmountMinor: 100},
		{Reference: "c", Channel: countrypack.PaymentChannelCash, AmountMinor: 100},
		{Reference: "d", Channel: countrypack.PaymentChannelCard, AmountMinor: 500},
	}
	rows, err := buildElectronicShareRows(pack, electronicShareTestDay, payments, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantOrder := []string{
		countrypack.PaymentChannelMobileMoney, countrypack.PaymentChannelCard,
		countrypack.PaymentChannelCash, countrypack.PaymentChannelCheque,
	}
	if len(rows) != len(wantOrder) {
		t.Fatalf("rows = %+v", rows)
	}
	for i, kind := range wantOrder {
		if rows[i].ChannelKind != kind {
			t.Fatalf("row %d kind = %q, want %q", i, rows[i].ChannelKind, kind)
		}
	}
	if rows[0].ElectronicShareCount != "0.5" || rows[0].ElectronicShareValue != "0.8" ||
		rows[2].Electronic || rows[3].Electronic {
		t.Fatalf("classified rows = %+v", rows)
	}
}

func TestBuildElectronicShareRowsLeavesOutReversedPayments(t *testing.T) {
	t.Parallel()
	pack := electronicShareTestPack()
	payments := []electronicSharePayment{
		{Reference: "payment-a", Channel: countrypack.PaymentChannelBankTransfer, AmountMinor: 2000,
			PartReferences: []string{"payment-a-1", electronicShareReversalA2}},
		{Reference: "payment-b", Channel: countrypack.PaymentChannelBankTransfer, AmountMinor: 1000,
			PartReferences: []string{electronicShareReversalB1}},
		{Reference: "payment-c", Channel: countrypack.PaymentChannelBankTransfer, AmountMinor: 9000},
	}
	reversed := map[string]bool{electronicShareReversalA2: true, "payment-c-1": true}
	rows, err := buildElectronicShareRows(pack, electronicShareTestDay, payments, reversed)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Count != 1 || rows[0].Value != "10.00" ||
		rows[0].ElectronicShareCount != "1" || rows[0].ElectronicShareValue != "1" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestBuildElectronicShareRowsRejectsMalformedInput(t *testing.T) {
	t.Parallel()
	pack := electronicShareTestPack()
	brokenKind := electronicShareTestPack()
	brokenKind.Payments.Channels = append(brokenKind.Payments.Channels,
		countrypack.PaymentChannel{Code: electronicShareBrokenCode, Kind: electronicShareUnknownCode})
	emptyCurrency := electronicShareTestPack()
	emptyCurrency.Currency = ""
	for _, tc := range []struct {
		name     string
		pack     *countrypack.Pack
		period   string
		payments []electronicSharePayment
	}{
		{"nil pack", nil, electronicShareTestDay, nil},
		{"bad period", pack, "31-01-2026", nil},
		{"blank channel", pack, electronicShareTestDay,
			[]electronicSharePayment{{Reference: "a", Channel: " ", AmountMinor: 100}}},
		{"unknown channel", pack, electronicShareTestDay,
			[]electronicSharePayment{{Reference: "a", Channel: electronicShareUnknownCode, AmountMinor: 100}}},
		{"broken configured kind", brokenKind, electronicShareTestDay,
			[]electronicSharePayment{{Reference: "a", Channel: electronicShareBrokenCode, AmountMinor: 100}}},
		{"zero amount", pack, electronicShareTestDay,
			[]electronicSharePayment{{Reference: "a", Channel: countrypack.PaymentChannelCash, AmountMinor: 0}}},
		{"kind overflow", pack, electronicShareTestDay, []electronicSharePayment{
			{Reference: "a", Channel: countrypack.PaymentChannelCash, AmountMinor: math.MaxInt64},
			{Reference: "b", Channel: countrypack.PaymentChannelCash, AmountMinor: 1},
		}},
		{"invalid currency", emptyCurrency, electronicShareTestDay,
			[]electronicSharePayment{{Reference: "a", Channel: countrypack.PaymentChannelCash, AmountMinor: 100}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := buildElectronicShareRows(tc.pack, tc.period, tc.payments, nil); err == nil {
				t.Fatal("malformed electronic share input was accepted")
			}
		})
	}
}

func TestElectronicShareRowsForTotalsRejectsWholeOverflow(t *testing.T) {
	t.Parallel()
	pack := electronicShareTestPack()
	totals := map[string]electronicShareTotals{
		countrypack.PaymentChannelBankTransfer: {count: 1, value: math.MaxInt64},
		countrypack.PaymentChannelCash:         {count: 1, value: 1},
	}
	if _, err := electronicShareRowsForTotals(pack, electronicShareTestDay, totals); err == nil {
		t.Fatal("overflowing total was accepted")
	}
}

func TestPaymentChannelKindResolution(t *testing.T) {
	t.Parallel()
	pack := electronicShareTestPack()
	for _, tc := range []struct {
		name string
		pack *countrypack.Pack
		code string
		want string
	}{
		{"configured alias", pack, electronicShareWalletCode, countrypack.PaymentChannelMobileMoney},
		{"configured code", pack, countrypack.PaymentChannelBankTransfer,
			countrypack.PaymentChannelBankTransfer},
		{"fallback kind", pack, countrypack.PaymentChannelCard, countrypack.PaymentChannelCard},
		{"unknown channel", pack, electronicShareUnknownCode, ""},
		{"blank channel", pack, " ", ""},
		{"nil pack", nil, countrypack.PaymentChannelCash, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := paymentChannelKind(tc.pack, tc.code)
			if (err != nil) != (tc.want == "") || got != tc.want {
				t.Fatalf("paymentChannelKind(%q) = %q, %v; want %q", tc.code, got, err, tc.want)
			}
		})
	}
}

func TestElectronicShareKindClassification(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind string
		want bool
	}{
		{countrypack.PaymentChannelBankTransfer, true},
		{countrypack.PaymentChannelMobileMoney, true},
		{countrypack.PaymentChannelOpenBanking, true},
		{countrypack.PaymentChannelCard, true},
		{countrypack.PaymentChannelCash, false},
		{countrypack.PaymentChannelCheque, false},
	} {
		if got := electronicShareKind(tc.kind); got != tc.want {
			t.Fatalf("electronicShareKind(%q) = %t, want %t", tc.kind, got, tc.want)
		}
	}
}

func TestElectronicShareReversalsPageAndPropagateErrors(t *testing.T) {
	t.Parallel()
	ledger := &electronicShareLedger{
		pages: map[string]ReceiptReferencePage{
			electronicShareTestAccount + "|": {References: []ReceiptEvidenceReference{
				{Kind: ReceiptEvidenceKindReceipt, Reference: "payment-a-1"},
				{Kind: ReceiptEvidenceKindReversal, Reference: electronicShareReversalA2},
			}, NextCursor: electronicShareNextCursor},
			electronicShareTestAccount + "|" + electronicShareNextCursor: {References: []ReceiptEvidenceReference{
				{Kind: ReceiptEvidenceKindReversal, Reference: electronicShareReversalB1},
			}},
		},
		errors: map[string]error{electronicShareMissingAcct: errors.New("missing bank account")},
	}
	if _, err := electronicShareReversals(t.Context(), ledger, electronicShareTestDay,
		[]string{electronicShareTestAccount, electronicShareMissingAcct}); err == nil {
		t.Fatal("ledger error was ignored")
	}
	ledger.errors = map[string]error{}
	reversed, err := electronicShareReversals(t.Context(), ledger, electronicShareTestDay,
		[]string{electronicShareTestAccount})
	if err != nil {
		t.Fatal(err)
	}
	if !reversed[electronicShareReversalA2] || !reversed[electronicShareReversalB1] ||
		reversed["payment-a-1"] {
		t.Fatalf("reversed = %v", reversed)
	}
}

func TestElectronicShareReversalsIgnoreUnknownBankAndStuckCursor(t *testing.T) {
	t.Parallel()
	missing := &electronicShareLedger{errors: map[string]error{
		electronicShareMissingAcct: domain.ErrNotFound,
	}}
	if _, err := electronicShareReversals(t.Context(), missing, electronicShareTestDay,
		[]string{electronicShareMissingAcct}); err != nil {
		t.Fatalf("not-found account error = %v", err)
	}
	const sameCursor = "same"
	stuck := &electronicShareLedger{pages: map[string]ReceiptReferencePage{
		electronicShareTestAccount + "|":              {NextCursor: sameCursor},
		electronicShareTestAccount + "|" + sameCursor: {NextCursor: sameCursor},
	}}
	if _, err := electronicShareReversals(t.Context(), stuck, electronicShareTestDay,
		[]string{electronicShareTestAccount}); err == nil {
		t.Fatal("stuck reversal cursor was accepted")
	}
}

func TestElectronicShareAccountsDeduplicatesAndSorts(t *testing.T) {
	t.Parallel()
	accounts := electronicShareAccounts([]electronicSharePayment{
		{BankAccount: "zeta"}, {BankAccount: "alpha"}, {BankAccount: "zeta"},
	})
	if len(accounts) != 2 || accounts[0] != "alpha" || accounts[1] != "zeta" {
		t.Fatalf("accounts = %v", accounts)
	}
}

func TestElectronicShareRowsGuards(t *testing.T) {
	t.Parallel()
	pack := electronicShareTestPack()
	if _, err := (ReportBuild{}).electronicShareRows(t.Context(), nil, electronicShareTestDay); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil pack error = %v", err)
	}
	if _, err := (ReportBuild{Pack: pack}).electronicShareRows(t.Context(), nil, "bad"); err == nil {
		t.Fatal("bad report day was accepted")
	}
	raw, err := (ReportBuild{Pack: pack}).electronicShareRows(t.Context(), nil, electronicShareTestDay)
	if err != nil || string(raw) != reportEmptyRows {
		t.Fatalf("nil ledger rows = %s, %v", raw, err)
	}
}
