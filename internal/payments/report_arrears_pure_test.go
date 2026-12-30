package payments

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const (
	reportPeriod  = "2026-01"
	reportTotal   = "150000.00"
	reportRevenue = "1000000.00"
	ageBandYoung  = "0-365"
	ageBandOld    = "over-365"
)

func arrearsTestPack() *countrypack.Pack {
	pack := reportPack(ReportKindArrearsAndPlans)
	pack.Currency = "example"
	pack.FractionalDigits = 2
	return pack
}

func sampleArrearsReport() ArrearsReport {
	return ArrearsReport{
		Currency: "example", Period: reportPeriod, PeriodState: "closed",
		Total: reportTotal,
		AgeBands: []ArrearsAgeBand{
			{Code: ageBandYoung, FromDays: 0},
			{Code: ageBandOld, FromDays: 366},
		},
		Stock: []ArrearsStockRow{
			{TaxType: "vat", AgeBand: ageBandYoung, Category: "collectable", Amount: "100000.00"},
			{TaxType: "vat", AgeBand: ageBandOld, Category: "collectable", Amount: "40000.00"},
			{TaxType: "vat", AgeBand: ageBandOld, Category: "disputed", Amount: "10000.00"},
		},
		RevenueByTreasuryCode: map[string]string{"11": reportRevenue},
	}
}

func TestBuildArrearsAndPlansRow(t *testing.T) {
	t.Parallel()
	pack := arrearsTestPack()
	report := sampleArrearsReport()
	outcomes := planOutcomes{Opened: 22, Completed: 15, Defaulted: 5, Terminated: 5}
	row, err := buildArrearsAndPlansRow(pack, report, outcomes)
	if err != nil {
		t.Fatal(err)
	}
	want := arrearsAndPlansRow{
		Period: reportPeriod, PeriodState: "closed",
		Arrears: reportTotal, Revenue: reportRevenue,
		ArrearsToRevenueRatio: "0.15", ArrearsOver12Months: "50000.00",
		PlansOpened: 22, PlansCompleted: 15, PlansDefaulted: 5, PlansTerminated: 5,
		CompletionRate: "0.75", DefaultRate: "0.25",
	}
	if row != want {
		t.Fatalf("row = %+v, want %+v", row, want)
	}
}

func TestBuildArrearsAndPlansRowOptionalFigures(t *testing.T) {
	t.Parallel()
	pack := arrearsTestPack()
	for _, tc := range []struct {
		name    string
		edit    func(*ArrearsReport)
		out     planOutcomes
		revenue string
		ratio   string
		old     string
		rate    string
	}{
		{
			name: "open period without revenue",
			edit: func(r *ArrearsReport) {
				r.PeriodState = "period_open"
				r.RevenueByTreasuryCode = nil
			},
			out: planOutcomes{Opened: 1},
			old: "50000.00",
		},
		{
			name:    "zero revenue has no ratio",
			edit:    func(r *ArrearsReport) { r.RevenueByTreasuryCode = map[string]string{"11": "0.00"} },
			revenue: "0.00",
			old:     "50000.00",
		},
		{
			name:    "negative revenue has no ratio",
			edit:    func(r *ArrearsReport) { r.RevenueByTreasuryCode = map[string]string{"11": "-500000.00"} },
			revenue: "-500000.00",
			old:     "50000.00",
		},
		{
			name:    "no plans ended has no rates",
			edit:    func(r *ArrearsReport) {},
			out:     planOutcomes{Opened: 3},
			revenue: reportRevenue,
			ratio:   "0.15",
			old:     "50000.00",
		},
		{
			name: "multiple treasury codes sum revenue",
			edit: func(r *ArrearsReport) {
				r.RevenueByTreasuryCode = map[string]string{"11": "600000.00", "12": "400000.00"}
			},
			revenue: reportRevenue,
			ratio:   "0.15",
			old:     "50000.00",
		},
		{
			name: "no stock rows has zero old arrears",
			edit: func(r *ArrearsReport) {
				r.Stock = nil
				r.Total = "0.00"
			},
			revenue: reportRevenue,
			ratio:   "0",
			old:     "0.00",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			report := sampleArrearsReport()
			tc.edit(&report)
			row, err := buildArrearsAndPlansRow(pack, report, tc.out)
			if err != nil {
				t.Fatal(err)
			}
			if row.Revenue != tc.revenue || row.ArrearsToRevenueRatio != tc.ratio ||
				row.ArrearsOver12Months != tc.old || row.CompletionRate != tc.rate ||
				row.DefaultRate != tc.rate {
				t.Fatalf("row = %+v", row)
			}
		})
	}
}

func TestArrearsReportFiguresRejectMalformedInput(t *testing.T) {
	t.Parallel()
	pack := arrearsTestPack()
	for _, tc := range []struct {
		name   string
		pack   *countrypack.Pack
		report ArrearsReport
	}{
		{"nil pack", nil, sampleArrearsReport()},
		{"currency mismatch", pack, func() ArrearsReport {
			r := sampleArrearsReport()
			r.Currency = "other"
			return r
		}()},
		{"bad total", pack, func() ArrearsReport {
			r := sampleArrearsReport()
			r.Total = "bad"
			return r
		}()},
		{"bad revenue", pack, func() ArrearsReport {
			r := sampleArrearsReport()
			r.RevenueByTreasuryCode = map[string]string{"11": "bad"}
			return r
		}()},
		{"unknown age band", pack, func() ArrearsReport {
			r := sampleArrearsReport()
			r.Stock[0].AgeBand = "missing"
			return r
		}()},
		{"bad stock amount", pack, func() ArrearsReport {
			r := sampleArrearsReport()
			r.Stock[2].Amount = "bad"
			return r
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := arrearsReportFigures(tc.pack, tc.report); err == nil {
				t.Fatal("malformed arrears report was accepted")
			}
			if _, err := buildArrearsAndPlansRow(tc.pack, tc.report, planOutcomes{}); err == nil {
				t.Fatal("malformed row was accepted")
			}
		})
	}
}

func TestReportPeriodBounds(t *testing.T) {
	t.Parallel()
	pack := arrearsTestPack()
	start, end, err := reportPeriodBounds(pack, reportPeriod)
	wantStart := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	wantEnd := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	if err != nil || !start.Equal(wantStart) || !end.Equal(wantEnd) {
		t.Fatalf("bounds = %v..%v, %v", start, end, err)
	}
	if _, _, err := reportPeriodBounds(pack, "2026-13"); err == nil {
		t.Fatal("invalid month was accepted")
	}
	if _, _, err := reportPeriodBounds(pack, "2026-1"); err == nil {
		t.Fatal("non-canonical month was accepted")
	}
	badZone := arrearsTestPack()
	badZone.Timezone = "Invalid/Zone"
	if _, _, err := reportPeriodBounds(badZone, reportPeriod); err == nil {
		t.Fatal("invalid pack timezone was accepted")
	}
}

func TestReportShare(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		part, whole int64
		want        string
	}{
		{15, 20, "0.75"},
		{5, 20, "0.25"},
		{1, 3, "0.333333"},
		{2, 3, "0.666667"},
		{0, 20, "0"},
		{1, 1, "1"},
		{5, 0, ""},
		{5, -1, ""},
	} {
		if got := reportShare(tc.part, tc.whole); got != tc.want {
			t.Fatalf("reportShare(%d, %d) = %q, want %q", tc.part, tc.whole, got, tc.want)
		}
	}
}
