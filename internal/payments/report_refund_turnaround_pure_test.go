package payments

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	refundTurnaroundTestDay    = "2026-02-15"
	refundTurnaroundTestPeriod = "2026-01"
	refundTurnaroundVAT        = "vat"
	refundTurnaroundIncome     = "income_tax"
	refundTurnaroundMissing    = "levy"
	refundTurnaroundPause      = "information_request"
)

func refundTurnaroundTestPack() *countrypack.Pack {
	return &countrypack.Pack{
		Timezone:         "UTC",
		Currency:         "example",
		FractionalDigits: 2,
		Payments: countrypack.PaymentsPolicy{Refunds: countrypack.RefundsPolicy{
			TaxTypes: map[string]countrypack.RefundTaxPolicy{
				refundTurnaroundVAT: {
					IntakeMode: countrypack.RefundIntakeClaim, PayoutFloor: "10.00",
					LimitDays: 30, DayKind: countrypack.RefundDayKindCalendar,
				},
				refundTurnaroundIncome: {
					IntakeMode: countrypack.RefundIntakeClaim, PayoutFloor: "10.00",
					LimitDays: 45, DayKind: countrypack.RefundDayKindCalendar,
				},
			},
		}},
	}
}

func refundTurnaroundDate(month time.Month, day int) time.Time {
	return time.Date(2026, month, day, 12, 0, 0, 0, time.UTC)
}

func refundTurnaroundTime(month time.Month, day int) time.Time {
	return time.Date(2026, month, day, 0, 0, 0, 0, time.UTC)
}

func refundTurnaroundAt(at time.Time) *time.Time {
	return &at
}

func TestBuildRefundTurnaroundRowsShareWithinThirtyDays(t *testing.T) {
	t.Parallel()
	pack := refundTurnaroundTestPack()
	created := refundTurnaroundDate(time.January, 1)
	claims := make([]refundTurnaroundClaim, 0, 10)
	for index, offset := range []int{0, 5, 10, 15, 20, 25, 29, 30} {
		outcome := created.AddDate(0, 0, offset)
		claims = append(claims, refundTurnaroundClaim{
			Reference: "within-" + string(rune('a'+index)), TaxType: refundTurnaroundVAT,
			ValueMinor: 1000, CreatedAt: created, OutcomeAt: refundTurnaroundAt(outcome),
		})
	}
	late := created.AddDate(0, 0, 40)
	claims = append(claims,
		refundTurnaroundClaim{
			Reference: "late", TaxType: refundTurnaroundVAT, ValueMinor: 1000,
			CreatedAt: created, OutcomeAt: refundTurnaroundAt(late),
		},
		refundTurnaroundClaim{
			Reference: "open", TaxType: refundTurnaroundVAT, ValueMinor: 1000,
			CreatedAt: refundTurnaroundDate(time.January, 11),
		},
	)
	rows, err := buildRefundTurnaroundRows(pack, refundTurnaroundTestDay, claims)
	if err != nil {
		t.Fatal(err)
	}
	want := refundTurnaroundRow{
		Period: refundTurnaroundTestPeriod, TaxType: refundTurnaroundVAT,
		Count: 10, Value: "100.00",
		WithinCount: 8, WithinValue: "80.00",
		OutsideCount: 2, OutsideValue: "20.00",
		WithinShareCount: "0.8", WithinShareValue: "0.8",
		OutsideShareCount: "0.2", OutsideShareValue: "0.2",
		LimitDays: 30,
	}
	if len(rows) != 1 || rows[0] != want {
		t.Fatalf("refund turnaround rows = %+v, want [%+v]", rows, want)
	}
}

func TestRefundTurnaroundEvaluateBoundsAndPauses(t *testing.T) {
	t.Parallel()
	pack := refundTurnaroundTestPack()
	cutoff := refundTurnaroundDate(time.February, 15)
	claimDay := refundTurnaroundDate(time.January, 1)
	paused := []RefundClockPause{{
		Reason: refundTurnaroundPause, OpenedAt: refundTurnaroundTime(time.January, 5),
		ClosedAt: refundTurnaroundAt(refundTurnaroundTime(time.January, 14)),
	}}
	for _, tc := range []struct {
		name    string
		cutoff  time.Time
		claim   refundTurnaroundClaim
		period  string
		elapsed int
		paused  int
		within  bool
		limit   int
	}{
		{
			name: "paid same day", cutoff: cutoff,
			claim: refundTurnaroundClaim{TaxType: refundTurnaroundVAT, CreatedAt: claimDay,
				OutcomeAt: refundTurnaroundAt(claimDay)},
			period: refundTurnaroundTestPeriod, within: true, limit: 30,
		},
		{
			name: "paid on limit", cutoff: cutoff,
			claim: refundTurnaroundClaim{TaxType: refundTurnaroundVAT, CreatedAt: claimDay,
				OutcomeAt: refundTurnaroundAt(claimDay.AddDate(0, 0, 30))},
			period: refundTurnaroundTestPeriod, elapsed: 30, within: true, limit: 30,
		},
		{
			name: "paid after limit", cutoff: cutoff,
			claim: refundTurnaroundClaim{TaxType: refundTurnaroundVAT, CreatedAt: claimDay,
				OutcomeAt: refundTurnaroundAt(claimDay.AddDate(0, 0, 31))},
			period: refundTurnaroundTestPeriod, elapsed: 31, limit: 30,
		},
		{
			name: "settled by set off", cutoff: cutoff,
			claim: refundTurnaroundClaim{TaxType: refundTurnaroundVAT, CreatedAt: claimDay,
				OutcomeAt: refundTurnaroundAt(claimDay.AddDate(0, 0, 10))},
			period: refundTurnaroundTestPeriod, elapsed: 10, within: true, limit: 30,
		},
		{
			name: "rejected", cutoff: cutoff,
			claim: refundTurnaroundClaim{TaxType: refundTurnaroundVAT, CreatedAt: claimDay,
				OutcomeAt: refundTurnaroundAt(claimDay.AddDate(0, 0, 12))},
			period: refundTurnaroundTestPeriod, elapsed: 12, within: true, limit: 30,
		},
		{
			name: "outcome after cutoff stays open", cutoff: cutoff,
			claim: refundTurnaroundClaim{TaxType: refundTurnaroundVAT, CreatedAt: claimDay,
				OutcomeAt: refundTurnaroundAt(cutoff.AddDate(0, 0, 5))},
			period: refundTurnaroundTestPeriod, elapsed: 45, limit: 30,
		},
		{
			name: "paused days beside not subtracted", cutoff: cutoff,
			claim: refundTurnaroundClaim{TaxType: refundTurnaroundVAT, CreatedAt: claimDay,
				OutcomeAt: refundTurnaroundAt(claimDay.AddDate(0, 0, 35)), Pauses: paused},
			period: refundTurnaroundTestPeriod, elapsed: 35, paused: 10, limit: 30,
		},
		{
			name: "open pause counts to cutoff", cutoff: cutoff,
			claim: refundTurnaroundClaim{TaxType: refundTurnaroundVAT, CreatedAt: claimDay,
				Pauses: []RefundClockPause{{
					Reason:   refundTurnaroundPause,
					OpenedAt: refundTurnaroundTime(time.February, 13),
				}}},
			period: refundTurnaroundTestPeriod, elapsed: 45, paused: 3, limit: 30,
		},
		{
			name: "overlapping pauses count once", cutoff: cutoff,
			claim: refundTurnaroundClaim{TaxType: refundTurnaroundVAT, CreatedAt: claimDay,
				OutcomeAt: refundTurnaroundAt(claimDay.AddDate(0, 0, 35)),
				Pauses: []RefundClockPause{
					{Reason: refundTurnaroundPause, OpenedAt: refundTurnaroundTime(time.January, 5),
						ClosedAt: refundTurnaroundAt(refundTurnaroundTime(time.January, 10))},
					{Reason: "verification", OpenedAt: refundTurnaroundTime(time.January, 8),
						ClosedAt: refundTurnaroundAt(refundTurnaroundTime(time.January, 14))},
				}},
			period: refundTurnaroundTestPeriod, elapsed: 35, paused: 10, limit: 30,
		},
		{
			name: "pause before claim is ignored", cutoff: cutoff,
			claim: refundTurnaroundClaim{TaxType: refundTurnaroundVAT,
				CreatedAt: refundTurnaroundDate(time.January, 10),
				OutcomeAt: refundTurnaroundAt(refundTurnaroundDate(time.January, 20)),
				Pauses: []RefundClockPause{{
					Reason: refundTurnaroundPause, OpenedAt: refundTurnaroundTime(time.January, 1),
					ClosedAt: refundTurnaroundAt(refundTurnaroundTime(time.January, 5)),
				}}},
			period: refundTurnaroundTestPeriod, elapsed: 10, within: true, limit: 30,
		},
		{
			name: "claim after cutoff clamps", cutoff: cutoff,
			claim: refundTurnaroundClaim{TaxType: refundTurnaroundVAT,
				CreatedAt: refundTurnaroundDate(time.February, 20)},
			period: "2026-02", limit: 30,
		},
		{
			name: "income tax limit", cutoff: cutoff,
			claim: refundTurnaroundClaim{TaxType: refundTurnaroundIncome, CreatedAt: claimDay,
				OutcomeAt: refundTurnaroundAt(claimDay.AddDate(0, 0, 40))},
			period: refundTurnaroundTestPeriod, elapsed: 40, within: true, limit: 45,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := refundTurnaroundEvaluate(pack, tc.cutoff, tc.claim)
			if err != nil {
				t.Fatal(err)
			}
			if result.Period != tc.period || result.ElapsedDays != tc.elapsed ||
				result.PausedDays != tc.paused || result.Within != tc.within ||
				result.LimitDays != tc.limit {
				t.Fatalf("result = %+v, want period %s elapsed %d paused %d within %t limit %d",
					result, tc.period, tc.elapsed, tc.paused, tc.within, tc.limit)
			}
		})
	}
}

func TestRefundTurnaroundUsesPackLocalDays(t *testing.T) {
	t.Parallel()
	pack := refundTurnaroundTestPack()
	pack.Timezone = "Etc/GMT-2"
	created := time.Date(2026, time.January, 31, 23, 30, 0, 0, time.UTC)
	outcome := time.Date(2026, time.February, 2, 21, 0, 0, 0, time.UTC)
	cutoff := time.Date(2026, time.February, 2, 0, 0, 0, 0, time.UTC)
	result, err := refundTurnaroundEvaluate(pack, cutoff,
		refundTurnaroundClaim{TaxType: refundTurnaroundVAT, CreatedAt: created,
			OutcomeAt: refundTurnaroundAt(outcome)})
	if err != nil {
		t.Fatal(err)
	}
	if result.Period != "2026-02" || result.ElapsedDays != 1 || !result.Within {
		t.Fatalf("local day result = %+v, want February period and one elapsed day", result)
	}
}

func TestBuildRefundTurnaroundRowsGroupsAndOrdersRows(t *testing.T) {
	t.Parallel()
	pack := refundTurnaroundTestPack()
	pause := []RefundClockPause{{
		Reason: refundTurnaroundPause, OpenedAt: refundTurnaroundTime(time.January, 16),
		ClosedAt: refundTurnaroundAt(refundTurnaroundTime(time.January, 20)),
	}}
	claims := []refundTurnaroundClaim{
		{Reference: "vat-a", TaxType: refundTurnaroundVAT, ValueMinor: 1000,
			CreatedAt: refundTurnaroundDate(time.January, 1),
			OutcomeAt: refundTurnaroundAt(refundTurnaroundDate(time.January, 10))},
		{Reference: "vat-b", TaxType: refundTurnaroundVAT, ValueMinor: 3000,
			CreatedAt: refundTurnaroundDate(time.January, 15),
			OutcomeAt: refundTurnaroundAt(refundTurnaroundDate(time.January, 20)), Pauses: pause},
		{Reference: "vat-c", TaxType: refundTurnaroundVAT, ValueMinor: 6000,
			CreatedAt: refundTurnaroundDate(time.January, 16),
			OutcomeAt: refundTurnaroundAt(time.Date(2026, time.February, 20, 12, 0, 0, 0, time.UTC))},
		{Reference: "income-a", TaxType: refundTurnaroundIncome, ValueMinor: 2000,
			CreatedAt: refundTurnaroundDate(time.January, 31),
			OutcomeAt: refundTurnaroundAt(refundTurnaroundDate(time.February, 14))},
		{Reference: "income-b", TaxType: refundTurnaroundIncome, ValueMinor: 4000,
			CreatedAt: refundTurnaroundDate(time.February, 1)},
	}
	rows, err := buildRefundTurnaroundRows(pack, refundTurnaroundTestDay, claims)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %+v, want three groups", rows)
	}
	assertRefundTurnaroundRow(t, rows[0], refundTurnaroundRow{
		Period: refundTurnaroundTestPeriod, TaxType: refundTurnaroundIncome,
		Count: 1, Value: "20.00", WithinCount: 1, WithinValue: "20.00",
		OutsideValue: "0.00", WithinShareCount: "1", WithinShareValue: "1",
		OutsideShareCount: "0", OutsideShareValue: "0", LimitDays: 45,
	})
	assertRefundTurnaroundRow(t, rows[1], refundTurnaroundRow{
		Period: refundTurnaroundTestPeriod, TaxType: refundTurnaroundVAT,
		Count: 3, Value: "100.00",
		WithinCount: 2, WithinValue: "40.00",
		OutsideCount: 1, OutsideValue: "60.00",
		WithinShareCount: "0.666667", WithinShareValue: "0.4",
		OutsideShareCount: "0.333333", OutsideShareValue: "0.6",
		LimitDays: 30, PausedDays: 5,
	})
	assertRefundTurnaroundRow(t, rows[2], refundTurnaroundRow{
		Period: "2026-02", TaxType: refundTurnaroundIncome,
		Count: 1, Value: "40.00", WithinValue: "0.00",
		OutsideCount: 1, OutsideValue: "40.00",
		WithinShareCount: "0", WithinShareValue: "0",
		OutsideShareCount: "1", OutsideShareValue: "1", LimitDays: 45,
	})
}

func assertRefundTurnaroundRow(t *testing.T, got, want refundTurnaroundRow) {
	t.Helper()
	if got != want {
		t.Fatalf("row = %+v, want %+v", got, want)
	}
}

func TestBuildRefundTurnaroundRowsRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	pack := refundTurnaroundTestPack()
	at := refundTurnaroundDate(time.January, 1)
	valid := refundTurnaroundClaim{
		Reference: "valid", TaxType: refundTurnaroundVAT, ValueMinor: 100, CreatedAt: at,
	}
	zeroLimit := refundTurnaroundTestPack()
	zeroLimit.Payments.Refunds.TaxTypes[refundTurnaroundVAT] = countrypack.RefundTaxPolicy{
		LimitDays: 0, DayKind: countrypack.RefundDayKindCalendar,
	}
	badCurrency := refundTurnaroundTestPack()
	badCurrency.Currency = ""
	badZone := refundTurnaroundTestPack()
	badZone.Timezone = "Invalid/Zone"
	for _, tc := range []struct {
		name   string
		pack   *countrypack.Pack
		day    string
		claims []refundTurnaroundClaim
	}{
		{"nil pack", nil, refundTurnaroundTestDay, []refundTurnaroundClaim{valid}},
		{"invalid day", pack, "2026-13-01", []refundTurnaroundClaim{valid}},
		{"short day", pack, "2026-1-1", []refundTurnaroundClaim{valid}},
		{"missing tax policy", pack, refundTurnaroundTestDay,
			[]refundTurnaroundClaim{{Reference: "x", TaxType: refundTurnaroundMissing,
				ValueMinor: 100, CreatedAt: at}}},
		{"zero limit", zeroLimit, refundTurnaroundTestDay, []refundTurnaroundClaim{valid}},
		{"zero value", pack, refundTurnaroundTestDay,
			[]refundTurnaroundClaim{{Reference: "x", TaxType: refundTurnaroundVAT, CreatedAt: at}}},
		{"negative value", pack, refundTurnaroundTestDay,
			[]refundTurnaroundClaim{{Reference: "x", TaxType: refundTurnaroundVAT,
				ValueMinor: -1, CreatedAt: at}}},
		{"value overflow", pack, refundTurnaroundTestDay, []refundTurnaroundClaim{
			{Reference: "x", TaxType: refundTurnaroundVAT,
				ValueMinor: math.MaxInt64, CreatedAt: at},
			{Reference: "y", TaxType: refundTurnaroundVAT, ValueMinor: 1, CreatedAt: at},
		}},
		{"invalid currency", badCurrency, refundTurnaroundTestDay,
			[]refundTurnaroundClaim{valid}},
		{"invalid timezone", badZone, refundTurnaroundTestDay,
			[]refundTurnaroundClaim{valid}},
		{"outcome invalid timezone", badZone, refundTurnaroundTestDay,
			[]refundTurnaroundClaim{{Reference: "x", TaxType: refundTurnaroundVAT,
				ValueMinor: 100, CreatedAt: at, OutcomeAt: refundTurnaroundAt(at)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := buildRefundTurnaroundRows(tc.pack, tc.day, tc.claims); err == nil {
				t.Fatal("invalid refund turnaround input was accepted")
			}
		})
	}
	var build ReportBuild
	if _, err := build.refundTurnaroundRows(t.Context(), nil, refundTurnaroundTestDay); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil pack rows error = %v", err)
	}
	if _, err := (ReportBuild{Pack: pack}).refundTurnaroundRows(t.Context(), nil, "bad"); err == nil {
		t.Fatal("invalid report day was accepted")
	}
	if _, err := (ReportBuild{Pack: badZone}).refundTurnaroundRows(t.Context(), nil, refundTurnaroundTestDay); err == nil {
		t.Fatal("invalid report timezone was accepted")
	}
}

func TestRefundTurnaroundRowFromTotalsRejectsInvalidMoney(t *testing.T) {
	t.Parallel()
	pack := refundTurnaroundTestPack()
	pack.FractionalDigits = -1
	key := refundTurnaroundKey{period: refundTurnaroundTestPeriod, taxType: refundTurnaroundVAT}
	if _, err := refundTurnaroundRowFromTotals(pack, key, refundTurnaroundTotals{count: 1, value: 100}); err == nil {
		t.Fatal("invalid money was accepted")
	}
}
