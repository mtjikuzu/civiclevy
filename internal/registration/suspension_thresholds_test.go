package registration

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// Given a pack that sets debit enforcement to 20 days and a debit notified 20
// days ago, when the daily recheck runs, then Enforcement receives 1 task.
func TestSuspensionThresholdsPackDebitEnforcementDays(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000811", "Lena", "Larch")
	clk := useMutableClock(t, fx.s)
	pack := *fx.s.svc.pack
	pack.Scheduling.DebitBalanceEnforcementDays = 20
	fx.s.svc.pack = &pack
	noticeDay := fixedInstant
	fx.balances.SeedBalance(TaxTypeBalance{
		TaxType: "vat", Amount: "90.00", Kind: BalanceKindDebit,
		Unpaid: true, PaymentNoticeDate: noticeDay.Format("2006-01-02"),
	})
	e3bOpenCase(t, fx, "pack enforcement threshold")

	clk.Set(noticeDay.AddDate(0, 0, 19))
	e3gRunDaily(t, fx, "req-thresholds-day-19")
	if got := e3gTaskCount(t, fx, SuspensionTaskDestinationEnforcement, SuspensionTaskActionEnforcement); got != 0 {
		t.Fatalf("enforcement tasks on day 19 = %d, want 0", got)
	}
	clk.Set(noticeDay.AddDate(0, 0, 20))
	e3gRunDaily(t, fx, "req-thresholds-day-20")
	if got := e3gTaskCount(t, fx, SuspensionTaskDestinationEnforcement, SuspensionTaskActionEnforcement); got != 1 {
		t.Fatalf("enforcement tasks on day 20 = %d, want 1", got)
	}
}

func TestDecideBalanceRouteUsesSuppliedEnforcementDays(t *testing.T) {
	t.Parallel()
	balance := TaxTypeBalance{
		Kind: BalanceKindDebit, Unpaid: true, PaymentNoticeDate: "2026-12-01",
	}
	for _, tc := range []struct {
		days      int
		today     string
		escalated bool
	}{
		{20, "2026-12-20", false},
		{20, "2026-12-21", true},
		{30, "2026-12-21", false},
		{30, "2026-12-31", true},
	} {
		got, err := DecideBalanceRoute(balance, tc.today, tc.days)
		if err != nil || got.Escalated != tc.escalated || got.Route != SuspensionRouteCollection {
			t.Fatalf("DecideBalanceRoute(days=%d, today=%s) = %+v, %v; want escalated=%v",
				tc.days, tc.today, got, err, tc.escalated)
		}
	}
}

func TestSuspensionThresholdsRequirePack(t *testing.T) {
	t.Parallel()
	s := &Service{}
	if _, err := s.debitEnforcementDays(); err == nil {
		t.Fatal("debitEnforcementDays without a pack = nil error, want error")
	}
	if _, err := s.unpostedReturnEscalationDays(); err == nil {
		t.Fatal("unpostedReturnEscalationDays without a pack = nil error, want error")
	}
	s.pack = &countrypack.Pack{}
	if _, err := s.debitEnforcementDays(); err == nil {
		t.Fatal("debitEnforcementDays with unset threshold = nil error, want error")
	}
	if _, err := s.unpostedReturnEscalationDays(); err == nil {
		t.Fatal("unpostedReturnEscalationDays with unset threshold = nil error, want error")
	}
	s.pack.Scheduling.DebitBalanceEnforcementDays = 20
	s.pack.Scheduling.UnpostedReturnEscalationDays = 3
	if got, err := s.debitEnforcementDays(); err != nil || got != 20 {
		t.Fatalf("debitEnforcementDays = %d, %v; want 20", got, err)
	}
	if got, err := s.unpostedReturnEscalationDays(); err != nil || got != 3 {
		t.Fatalf("unpostedReturnEscalationDays = %d, %v; want 3", got, err)
	}
}
