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
	refundAgeingTestDay    = "2026-01-31"
	refundAgeingBandFirst  = "0-5"
	refundAgeingBandSecond = "6-15"
	refundAgeingBandThird  = "16-30"
	refundAgeingBandOldest = "over-30"
)

func refundAgeingTestPack() *countrypack.Pack {
	to5, to15, to30 := 5, 15, 30
	return &countrypack.Pack{
		Timezone:         "UTC",
		Currency:         "example",
		FractionalDigits: 2,
		Accounting: countrypack.AccountingPolicy{Reports: countrypack.ReportsPolicy{
			RefundAgeBands: []countrypack.AgeBand{
				{Code: refundAgeingBandFirst, FromDays: 0, ToDays: &to5},
				{Code: refundAgeingBandSecond, FromDays: 6, ToDays: &to15},
				{Code: refundAgeingBandThird, FromDays: 16, ToDays: &to30},
				{Code: refundAgeingBandOldest, FromDays: 31},
			},
		}},
	}
}

func TestRefundAgeingStageMapping(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		state      string
		cancelling bool
		stage      string
		open       bool
	}{
		{"submitted", refundSubmitted, false, refundAgeingStageVerification, true},
		{"verifying", refundVerifying, false, refundAgeingStageVerification, true},
		{"reserved", refundReserved, false, refundAgeingStageApproval, true},
		{"pending approval", refundPendingApproval, false, refundAgeingStageApproval, true},
		{"reducing", RefundClaimStateReducing, false, refundAgeingStageApproval, true},
		{"approved", refundApproved, false, refundAgeingStageApproval, true},
		{"awaiting funding", RefundClaimStateAwaitingFunding, false, refundAgeingStageAwaitingFunding, true},
		{"offsetting", RefundClaimStateOffsetting, false, refundAgeingStageAwaitingFunding, true},
		{"queued", RefundClaimStateQueued, false, refundAgeingStageQueued, true},
		{"withdrawn cancelling", RefundClaimStateWithdrawn, true, refundAgeingStageVerification, true},
		{"rejected cancelling", RefundClaimStateRejected, true, refundAgeingStageVerification, true},
		{"withdrawn closed", RefundClaimStateWithdrawn, false, "", false},
		{"rejected closed", RefundClaimStateRejected, false, "", false},
		{"refused", refundRefused, false, "", false},
		{"settled by set off", RefundClaimStateSettledBySetOff, false, "", false},
		{"carried forward", refundCarriedForward, false, "", false},
		{"unknown", "other", false, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stage, open := refundAgeingStage(tc.state, tc.cancelling)
			if stage != tc.stage || open != tc.open {
				t.Fatalf("stage(%q, %t) = %q, %t; want %q, %t",
					tc.state, tc.cancelling, stage, open, tc.stage, tc.open)
			}
		})
	}
}

func TestRefundAgeingBandSelection(t *testing.T) {
	t.Parallel()
	pack := refundAgeingTestPack()
	bands := pack.Accounting.Reports.RefundAgeBands
	for _, tc := range []struct {
		age  int
		band string
	}{
		{0, refundAgeingBandFirst}, {5, refundAgeingBandFirst},
		{6, refundAgeingBandSecond}, {15, refundAgeingBandSecond},
		{16, refundAgeingBandThird}, {30, refundAgeingBandThird},
		{31, refundAgeingBandOldest}, {400, refundAgeingBandOldest},
	} {
		band, err := refundAgeingBand(tc.age, bands)
		if err != nil || band != tc.band {
			t.Fatalf("band(%d) = %q, %v; want %q", tc.age, band, err, tc.band)
		}
	}
	if _, err := refundAgeingBand(3, nil); err == nil {
		t.Fatal("empty age bands were accepted")
	}
	to5 := 5
	if _, err := refundAgeingBand(10, []countrypack.AgeBand{
		{Code: refundAgeingBandFirst, FromDays: 0, ToDays: &to5},
	}); err == nil {
		t.Fatal("age outside the bands was accepted")
	}
}

func TestRefundAgeingUsesPackLocalDays(t *testing.T) {
	t.Parallel()
	pack := refundAgeingTestPack()
	pack.Timezone = "Etc/GMT-2"
	created := time.Date(2026, 1, 30, 23, 30, 0, 0, time.UTC)
	age, err := refundAgeingAgeDays(pack, refundAgeingTestDay, created)
	if err != nil || age != 0 {
		t.Fatalf("local day age = %d, %v; want 0", age, err)
	}
	later := time.Date(2026, 2, 2, 0, 30, 0, 0, time.UTC)
	if age, err := refundAgeingAgeDays(pack, refundAgeingTestDay, later); err != nil || age != 0 {
		t.Fatalf("future claim age = %d, %v; want 0", age, err)
	}
}

func TestBuildRefundAgeingRowsBucketsAndValues(t *testing.T) {
	t.Parallel()
	pack := refundAgeingTestPack()
	created := func(day int) time.Time {
		return time.Date(2026, 1, day, 12, 0, 0, 0, time.UTC)
	}
	claims := []refundAgeingClaim{
		{State: RefundClaimStateAwaitingFunding, ValueMinor: 10000, CreatedAt: created(29)},
		{State: RefundClaimStateAwaitingFunding, ValueMinor: 20000, CreatedAt: created(21)},
		{State: RefundClaimStateAwaitingFunding, ValueMinor: 30000, CreatedAt: time.Date(2025, 12, 22, 12, 0, 0, 0, time.UTC)},
		{State: refundPendingApproval, ValueMinor: 500, CreatedAt: created(26)},
		{State: RefundClaimStateQueued, ValueMinor: 700, CreatedAt: time.Date(2025, 12, 31, 12, 0, 0, 0, time.UTC)},
		{State: refundSubmitted, ValueMinor: 900, CreatedAt: created(31)},
		{State: refundRefused, ValueMinor: 999, CreatedAt: created(29)},
	}
	rows, err := buildRefundAgeingRows(pack, refundAgeingTestDay, claims)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(refundAgeingStages)*len(pack.Accounting.Reports.RefundAgeBands) {
		t.Fatalf("rows = %d, want all stage and band cells", len(rows))
	}
	total := 0
	for _, row := range rows {
		total += row.Count
	}
	if total != 6 {
		t.Fatalf("total count = %d, want 6", total)
	}
	assertRefundAgeingCell(t, rows, refundAgeingStageAwaitingFunding, refundAgeingBandFirst, 1, "100.00")
	assertRefundAgeingCell(t, rows, refundAgeingStageAwaitingFunding, refundAgeingBandSecond, 1, "200.00")
	assertRefundAgeingCell(t, rows, refundAgeingStageAwaitingFunding, refundAgeingBandThird, 0, "0.00")
	assertRefundAgeingCell(t, rows, refundAgeingStageAwaitingFunding, refundAgeingBandOldest, 1, "300.00")
	assertRefundAgeingCell(t, rows, refundAgeingStageApproval, refundAgeingBandFirst, 1, "5.00")
	assertRefundAgeingCell(t, rows, refundAgeingStageQueued, refundAgeingBandOldest, 1, "7.00")
	assertRefundAgeingCell(t, rows, refundAgeingStageVerification, refundAgeingBandFirst, 1, "9.00")
}

func assertRefundAgeingCell(t *testing.T, rows []refundAgeingRow, stage, band string, count int, value string) {
	t.Helper()
	for _, row := range rows {
		if row.Stage == stage && row.AgeBand == band {
			if row.Count != count || row.Value != value {
				t.Fatalf("%s/%s = %d %s, want %d %s", stage, band, row.Count, row.Value, count, value)
			}
			return
		}
	}
	t.Fatalf("missing cell %s/%s", stage, band)
}

func TestBuildRefundAgeingRowsRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	pack := refundAgeingTestPack()
	now := time.Date(2026, 1, 30, 12, 0, 0, 0, time.UTC)
	claim := refundAgeingClaim{State: refundSubmitted, ValueMinor: 100, CreatedAt: now}
	for _, tc := range []struct {
		name  string
		pack  *countrypack.Pack
		day   string
		claim refundAgeingClaim
	}{
		{"nil pack", nil, refundAgeingTestDay, claim},
		{"empty bands", func() *countrypack.Pack {
			p := refundAgeingTestPack()
			p.Accounting.Reports.RefundAgeBands = nil
			return p
		}(), refundAgeingTestDay, claim},
		{"invalid day", pack, "2026-13-01", claim},
		{"invalid timezone", func() *countrypack.Pack {
			p := refundAgeingTestPack()
			p.Timezone = "Invalid/Zone"
			return p
		}(), refundAgeingTestDay, claim},
		{"negative value", pack, refundAgeingTestDay, refundAgeingClaim{
			State: refundSubmitted, ValueMinor: -1, CreatedAt: now,
		}},
		{"value overflow", pack, refundAgeingTestDay, refundAgeingClaim{
			State: refundSubmitted, ValueMinor: math.MaxInt64, CreatedAt: now,
		}},
		{"missing band", func() *countrypack.Pack {
			p := refundAgeingTestPack()
			to5 := 5
			p.Accounting.Reports.RefundAgeBands = []countrypack.AgeBand{
				{Code: refundAgeingBandFirst, FromDays: 0, ToDays: &to5},
			}
			return p
		}(), refundAgeingTestDay, refundAgeingClaim{
			State: refundSubmitted, ValueMinor: 100, CreatedAt: time.Date(2026, 1, 20, 12, 0, 0, 0, time.UTC),
		}},
		{"invalid money", func() *countrypack.Pack {
			p := refundAgeingTestPack()
			p.Currency = ""
			return p
		}(), refundAgeingTestDay, claim},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			claims := []refundAgeingClaim{tc.claim}
			if tc.name == "value overflow" {
				claims = append(claims, refundAgeingClaim{
					State: refundSubmitted, ValueMinor: 1, CreatedAt: now,
				})
			}
			if _, err := buildRefundAgeingRows(tc.pack, tc.day, claims); err == nil {
				t.Fatal("invalid refund ageing input was accepted")
			}
		})
	}
	var build ReportBuild
	if _, err := build.refundAgeingRows(t.Context(), nil, refundAgeingTestDay); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil pack rows error = %v", err)
	}
	if _, err := (ReportBuild{Pack: pack}).refundAgeingRows(t.Context(), nil, "bad"); err == nil {
		t.Fatal("invalid report day was accepted")
	}
}
