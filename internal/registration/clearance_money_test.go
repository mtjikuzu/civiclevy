package registration

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestClearanceChecksDebitBeforeWriteOff(t *testing.T) {
	t.Parallel()
	p := &countrypack.Pack{Currency: "ABC", FractionalDigits: 2}
	p.Scheduling.DebitBalanceEnforcementDays = 10
	p.Deregistration.BalanceTolerance = "0.20"
	s := &Service{pack: p}
	text, tolerance, err := s.clearanceTolerance()
	if err != nil {
		t.Fatal(err)
	}
	in := deregistrationBalanceInput{toleranceText: text, tolerance: tolerance}
	for _, balance := range []TaxTypeBalance{
		{Kind: BalanceKindDebit, Amount: "0.20", Currency: "DEF"},
		{Kind: BalanceKindDebit, Amount: "0.001"},
		{Kind: BalanceKindDebit, Amount: "-0.10"},
		{Kind: BalanceKindDebit, Amount: "184467440737095516.16"},
	} {
		in.balance = balance
		detail, outcome, reason, err := s.evaluateDeregistrationBalanceTx(t.Context(), nil, in)
		if err == nil || detail != nil || outcome != "" || reason != "" {
			t.Errorf("invalid debit %+v returned %v, %q, %q, %v", balance, detail, outcome, reason, err)
		}
	}
	in.balance = TaxTypeBalance{Kind: BalanceKindDebit, Amount: "0.20", Currency: p.Currency}
	detail, outcome, reason, err := s.evaluateDeregistrationBalanceTx(t.Context(), nil, in)
	if err != nil || outcome != SuspensionCheckPassed || reason != DeregistrationReasonDebitWithinTolerance || detail["write_off"] != true {
		t.Fatalf("at tolerance: %v, %q, %q, %v", detail, outcome, reason, err)
	}
}
