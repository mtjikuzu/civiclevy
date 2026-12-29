package payments

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestRefundEligibility(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ amount, free, held, net, state, reason string }{
		{"9.99", "150.00", "0.00", "110.00", "", "below_refund_floor"},
		{"10.00", "150.00", "0.00", "110.00", "submitted", ""},
		{"110.00", "150.00", "0.00", "110.00", "submitted", ""},
		{"110.01", "150.00", "0.00", "110.00", "", "amount_above_refundable_credit"},
		{"500.00", "300.00", "0.00", "600.00", "", "amount_above_reservable_credit"},
		{"150.00", "250.00", "100.00", "350.00", "submitted", ""},
		{"250.00", "250.00", "100.00", "350.00", "submitted", ""},
		{"300.00", "250.00", "100.00", "350.00", "verifying", ""},
		{"400.00", "250.00", "100.00", "350.00", "", "amount_above_reservable_credit"},
		{"invalid", "150.00", "0.00", "110.00", "", string(domain.CodeInvalid)},
	} {
		t.Run(tc.amount, func(t *testing.T) {
			t.Parallel()
			free, _ := pack.Money(tc.free)
			held, _ := pack.Money(tc.held)
			total, _ := free.Add(held)
			credit := ReservableCredit{Free: tc.free, Held: tc.held, Reservable: total.String(), Credits: []ReservableCreditLot{{CreditReference: "free"}, {Held: true, CreditReference: "held"}}}
			claim := RefundClaim{Amount: tc.amount, TaxType: "vat", RefundableNetCredit: tc.net}
			_, err := claim.evaluate(pack, credit)
			if tc.reason != "" {
				checkRefundValidation(t, err, tc.reason, total.String(), tc.held, tc.net)
			} else if err != nil || claim.State != tc.state || (claim.CreditReference == "held") != (tc.state == "verifying") {
				t.Fatalf("claim = %+v, err %v", claim, err)
			}
		})
	}
}

func checkRefundValidation(t *testing.T, err error, reason, reservable, held, net string) {
	t.Helper()
	var validation *payoutValidationError
	if !errors.As(err, &validation) || len(validation.Issues) != 1 {
		t.Fatalf("expected %s, got %v", reason, err)
	}
	issue := validation.Issues[0]
	if issue.Pointer != "/amount" || issue.Reason != reason {
		t.Fatalf("issue=%+v", issue)
	}
	if strings.HasPrefix(reason, "amount_above_") {
		for _, field := range []string{"reservable_credit=" + reservable, "held_credit=" + held, "refundable_net_credit=" + net} {
			if !strings.Contains(issue.Detail, field) {
				t.Fatalf("missing %s in %s", field, issue.Detail)
			}
		}
	}
}

func TestRefundClaimFailsClosedOnIncompleteLedgerFacts(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(clock.NewFixedClock(now))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(*refundTestLedger)
		want   error
	}{
		{"account not owned", func(l *refundTestLedger) { l.balance.Accounts = nil }, domain.ErrNotFound},
		{"ledger account missing", func(l *refundTestLedger) { l.creditErr = domain.ErrNotFound }, domain.ErrNotFound},
		{"wrong taxpayer", func(l *refundTestLedger) { l.balance.Taxpayer = "other" }, domain.ErrUnavailable},
		{"missing type", func(l *refundTestLedger) { l.balance.Accounts[0].TaxType = "" }, domain.ErrUnavailable},
		{"other currency", func(l *refundTestLedger) { l.credit.Currency = "other" }, domain.ErrUnavailable},
		{"other account", func(l *refundTestLedger) { l.credit.AccountReference = "other" }, domain.ErrUnavailable},
		{"empty net credit", func(l *refundTestLedger) { l.balance.RefundableNetCredit = "" }, domain.ErrUnavailable},
		{"inconsistent held amount", func(l *refundTestLedger) { l.credit.Held = "10.00" }, domain.ErrUnavailable},
		{"missing held lot", func(l *refundTestLedger) { l.credit.Free, l.credit.Held = "0.00", "150.00" }, domain.ErrUnavailable},
	} {
		l := refundLedger(pack.Currency)
		tc.change(l)
		s := refundClaims{pack: pack, ledger: l}
		c := RefundClaim{TaxpayerReference: payoutTestTaxpayer, AccountReference: refundTestAccount, Amount: "10.00", Currency: pack.Currency}
		err := s.balance(t.Context(), &c, now)
		if err == nil {
			var credit ReservableCredit
			credit, err = s.credit(t.Context(), &c)
			if err == nil {
				_, err = c.evaluate(pack, credit)
			}
		}
		if !errors.Is(err, tc.want) || c.State != "" {
			t.Errorf("%s: claim %+v, err %v", tc.name, c, err)
		}
	}
}

func TestRefundPayoutCoolingOff(t *testing.T) {
	t.Parallel()
	if err := refundPayoutEligible("cooling_off"); conflictReason(err) != domain.ReasonPayoutAccountCoolingOff {
		t.Fatalf("cooling destination = %v", err)
	}
}
