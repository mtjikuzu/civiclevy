package payments_test

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func paymentsTestClock() clock.Clock {
	return clock.NewFixedClock(time.Date(2026, time.June, 15, 12, 0, 0, 0, time.UTC))
}

func TestReferencePackRefundPolicyReadable(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(paymentsTestClock())
	if err != nil {
		t.Fatal(err)
	}
	policy, ok, err := payments.RefundPolicyFor(pack, "vat")
	if err != nil || !ok {
		t.Fatalf("RefundPolicyFor = %+v, %t, %v", policy, ok, err)
	}
	if policy.TaxType != "vat" || policy.IntakeMode != payments.RefundIntakeClaim ||
		policy.PayoutFloorMinor != 1000 || policy.LimitDays != 30 ||
		policy.DayKind != payments.RefundDayKindCalendar ||
		policy.InformationRequestDays != 15 || len(policy.PauseReasons) != 4 || !pack.HasRefundPauseReason("payout_account_cooling_off") || !pack.HasRefundPauseReason("audit_referral") {
		t.Fatalf("vat refund policy = %+v", policy)
	}
	if _, ok, err := payments.RefundPolicyFor(pack, "income_tax"); ok || err != nil {
		t.Fatalf("missing tax policy = ok %t, err %v", ok, err)
	}
	var missing *countrypack.Pack
	if _, ok, err := payments.RefundPolicyFor(missing, "vat"); ok || err != nil {
		t.Fatalf("nil pack policy = ok %t, err %v", ok, err)
	}
}

func TestRefundPolicyForReportsInvalidFloor(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(paymentsTestClock())
	if err != nil {
		t.Fatal(err)
	}
	configured := pack.Payments.Refunds.TaxTypes["vat"]
	configured.PayoutFloor = "not-money"
	pack.Payments.Refunds.TaxTypes["vat"] = configured
	if _, ok, err := payments.RefundPolicyFor(pack, "vat"); ok || err == nil {
		t.Fatalf("invalid floor = ok %t, err %v", ok, err)
	}
}

func TestRefundPolicyDaysBetween(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(paymentsTestClock())
	if err != nil {
		t.Fatal(err)
	}
	pack.Calendar.Holidays = []string{"2027-02-22"}
	base, ok, err := payments.RefundPolicyFor(pack, "vat")
	if err != nil || !ok {
		t.Fatalf("RefundPolicyFor = %+v, %t, %v", base, ok, err)
	}
	working := base
	working.DayKind = payments.RefundDayKindWorking
	var missing *countrypack.Pack
	friday := time.Date(2027, time.February, 19, 0, 0, 0, 0, time.UTC)
	tuesday := time.Date(2027, time.February, 23, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name          string
		policy        payments.RefundPolicy
		pack          *countrypack.Pack
		start, finish time.Time
		want          int
	}{
		{"calendar range with holiday", base, pack, friday, tuesday, 5},
		{"reversed calendar range", base, pack, tuesday, friday, 0},
		{"working range with holiday", working, pack, friday, tuesday, 2},
		{"reversed working range", working, pack, tuesday, friday, 0},
		{"working range without pack", working, missing, friday, tuesday, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.policy.DaysBetween(tc.pack, tc.start, tc.finish); got != tc.want {
				t.Fatalf("DaysBetween = %d, want %d", got, tc.want)
			}
		})
	}
}
