package payments

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/remittance"
)

func TestBankCreditUsesOrderAmountRule(t *testing.T) {
	t.Parallel()
	pack, _ := paymentTestPack(t)
	for _, tc := range []struct {
		name, kind string
		minor      int64
		want       string
	}{
		{"exact", OrderKindComposed, prefAmountMinor, ""},
		{"short exact", OrderKindComposed, 50000, bankAmountNotAllowed},
		{"excess exact", OrderKindNonTax, prefAmountMinor + 1, bankAmountNotAllowed},
		{"partial", OrderKindLiability, 50000, ""},
		{"full instalment", OrderKindPlan, prefAmountMinor, ""},
		{"excess instalment", OrderKindPlan, prefAmountMinor + 1, bankAmountNotAllowed},
		{"open", OrderKindAccount, prefAmountMinor + 1, ""},
		{"missing policy", "unknown", prefAmountMinor, bankAmountNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			order := storedPaymentOrder{State: PaymentOrderStateIssued, Kind: tc.kind, Currency: pack.Currency, AmountMinor: prefAmountMinor}
			if got := bankOrderRefusal(pack, order, StatementLine{AmountMinor: tc.minor, ValueOn: prefToday}); got != tc.want {
				t.Fatalf("refusal = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBankCreditOrderValidity(t *testing.T) {
	t.Parallel()
	pack, _ := paymentTestPack(t)
	for _, tc := range []struct {
		state, from, until, currency string
		want                         domain.Code
	}{
		{PaymentOrderStateCancelled, "", "", pack.Currency, domain.ReasonOrderClosed},
		{PaymentOrderStatePartPaid, prefToday, prefTomorrow, pack.Currency, ""},
		{PaymentOrderStateIssued, "", prefToday, pack.Currency, domain.ReasonPaymentReferenceExpired},
		{PaymentOrderStateIssued, prefTomorrow, "", pack.Currency, "payment_reference_not_yet_valid"},
		{PaymentOrderStateIssued, "", "", "different", "currency_mismatch"},
	} {
		order := storedPaymentOrder{State: tc.state, Kind: OrderKindLiability, Currency: tc.currency,
			AmountMinor: prefAmountMinor, ValidFrom: tc.from, ValidUntil: tc.until}
		if got := bankOrderRefusal(pack, order, StatementLine{AmountMinor: 1, ValueOn: prefToday}); got != string(tc.want) {
			t.Errorf("order %+v: refusal = %q, want %q", order, got, tc.want)
		}
	}
}

func TestStatementLineClassification(t *testing.T) {
	t.Parallel()
	pack, _ := paymentTestPack(t)
	matcher, err := remittance.New(pack.Payments.Matching)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name               string
		line               StatementLine
		outcome, reference string
	}{
		{"ordinary debit", StatementLine{AmountMinor: -1, CreditorReference: prefValidRef}, "ignored", ""},
		{"returned debit", StatementLine{AmountMinor: -1, Returned: true}, "return", ""},
		{"empty", StatementLine{AmountMinor: 1}, bankUnmatched, ""},
		{"zero", StatementLine{CreditorReference: prefValidRef}, bankUnmatched, ""},
		{"batch total", StatementLine{AmountMinor: 1, Batch: true, ReferenceText: prefValidRef}, bankUnmatched, ""},
		{"invalid structured", StatementLine{AmountMinor: 1, CreditorReference: prefWrongRef, ReferenceText: prefValidRef}, bankUnmatched, ""},
		{"ambiguous", StatementLine{AmountMinor: 1, ReferenceText: prefValidRef + " 1747"}, bankUnmatched, ""},
		{"free text", StatementLine{AmountMinor: 1, ReferenceText: "Transfer RF61 EXV0 0017"}, "", prefValidRef},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ref, result := tc.line.classify(matcher)
			if ref != tc.reference || result.outcome != tc.outcome || (result.outcome == bankUnmatched && result.reason == "") {
				t.Fatalf("reference = %q, result = %+v", ref, result)
			}
		})
	}
}
