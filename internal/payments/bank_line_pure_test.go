package payments

import (
	"errors"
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
		{"liability overpayment", OrderKindLiability, prefAmountMinor + 1, ""},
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
		{PaymentOrderStateExpired, "", "", pack.Currency, domain.ReasonPaymentReferenceExpired},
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

func TestUnmatchedPayerReference(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, ref, entry, want string }{
		{"reference wins", prefValidRef, "E-001", prefValidRef},
		{"entry fallback", "", "E-001", "E-001"},
		{"blank entry fallback", " ", " ", bankUnmatchedPayer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := unmatchedPayerReference(tc.ref, tc.entry); got != tc.want {
				t.Fatalf("payer = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestStatementLineReferenceReasons(t *testing.T) {
	t.Parallel()
	pack, _ := paymentTestPack(t)
	matcher, err := remittance.New(pack.Payments.Matching)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, structured, text, want string
	}{
		{"no reference", "", "", bankReferenceMissing},
		{"words only", "", "Transfer from payer", bankReferenceMissing},
		{"damaged structured", prefWrongRef, prefValidRef, reasonPaymentReferenceInvalid},
		{"damaged free text", "", "Invoice " + prefWrongRef, reasonPaymentReferenceInvalid},
		{"ambiguous", "", prefValidRef + " RF91EXV17", bankAmbiguousReference},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			line := StatementLine{AmountMinor: 100, CreditorReference: tc.structured,
				ReferenceText: tc.text}
			ref, result := line.reference(matcher, false)
			if ref != "" || result.outcome != bankUnmatched || result.reason != tc.want {
				t.Fatalf("reference = %q, result = %+v, want %q", ref, result, tc.want)
			}
		})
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
			result := tc.line.classify()
			var ref string
			if result.outcome == "" {
				ref, result = tc.line.reference(matcher, false)
			}
			if ref != tc.reference || result.outcome != tc.outcome || (result.outcome == bankUnmatched && result.reason == "") {
				t.Fatalf("reference = %q, result = %+v", ref, result)
			}
		})
	}
}

func TestBankCreditConfirmation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state  string
		clears bool
		amount int64
		reason string
		clear  bool
	}{
		{PaymentStateReceived, false, 100, "", false},
		{PaymentStateReceived, true, 100, "", true},
		{PaymentStateReceived, true, 90, bankAmountDiffers, false},
		{PaymentStateReceived, false, 90, string(domain.ReasonPaymentReferenceConflict), false},
		{PaymentStateCleared, false, 90, "", false},
		{PaymentStateCleared, true, 90, "", false},
		{PaymentStateCancelled, true, 100, string(domain.ReasonInvalidState), false},
	} {
		row := storedPayment{Reference: "pay-1", State: tc.state, AmountMinor: 100}
		got, shouldClear := (StatementLine{AmountMinor: tc.amount}).confirm(row, tc.clears)
		want := bankLineResult{outcome: bankMatched, payment: row.Reference}
		if tc.reason != "" {
			want = unmatchedLine(tc.reason)
		}
		if got != want || shouldClear != tc.clear {
			t.Errorf("%+v gave %+v, clear=%t", tc, got, shouldClear)
		}
	}
}

func TestSettlementMatchesProviderCreditAcrossBookingDays(t *testing.T) {
	t.Parallel()
	pack, c := paymentTestPack(t)
	channel := pack.Payments.Channels[0]
	line := StatementLine{EntryReference: paymentTestProvRef, ValueOn: prefToday, AmountMinor: 75}
	cmd := paymentCommand{settlement: true, value: settlementValue(pack, channel, line, "")}
	callback := storedPayment{
		Channel: channel.Code, BankAccount: channel.BankAccount, Currency: pack.Currency,
		FractionalDigits: pack.FractionalDigits, AmountMinor: line.AmountMinor, ValueOn: prefYesterday,
		PaymentReference: prefValidRef, PayerReference: paymentTestPayer,
		Part: paymentPartFor("prior", cmd.value, c.Now()),
	}
	for _, tc := range []struct {
		name   string
		change func(*storedPayment)
		want   bool
	}{
		{"different date and remittance", func(*storedPayment) {}, true},
		{"different account", func(p *storedPayment) { p.BankAccount = paymentTestOther }, false},
		{"different channel", func(p *storedPayment) { p.Channel = paymentTestOther }, false},
		{"different provider", func(p *storedPayment) { p.Part.Provider = paymentTestOther }, false},
		{"different reference", func(p *storedPayment) { p.Part.ProviderReference = paymentTestOther }, false},
		{"different amount", func(p *storedPayment) { p.AmountMinor++ }, false},
		{"different currency", func(p *storedPayment) { p.Currency = paymentTestOther }, false},
		{"different scale", func(p *storedPayment) { p.FractionalDigits++ }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			row := callback
			tc.change(&row)
			if got := cmd.matchesExisting(row); got != tc.want {
				t.Fatalf("settlement match = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestProviderSettlementWatchDisabledByDefault(t *testing.T) {
	t.Parallel()
	pack, c := paymentTestPack(t)
	watch := ProviderSettlementWatch{Pack: pack, Clock: c}
	if err := watch.RunDaily(t.Context(), "missing"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing store = %v", err)
	}
	watch.Store = &Store{}
	if watch.Name() != JobProviderSettlementWatch || watch.RunDaily(t.Context(), "disabled") != nil {
		t.Fatal("disabled watch should not access the database")
	}
}
