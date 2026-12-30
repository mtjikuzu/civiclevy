package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// ReportKindArrearsAndPlans is the arrears age and plan outcome report.
	ReportKindArrearsAndPlans = "arrears_and_plans"
	reportPeriodLayout        = "2006-01"
	reportOldArrearsDays      = 365
	reportRateScale           = 6
)

type arrearsAndPlansRow struct {
	Period                string `json:"period"`
	PeriodState           string `json:"period_state"`
	Arrears               string `json:"arrears"`
	Revenue               string `json:"revenue"`
	ArrearsToRevenueRatio string `json:"arrears_to_revenue_ratio"`
	ArrearsOver12Months   string `json:"arrears_over_12_months"`
	PlansOpened           int    `json:"plans_opened"`
	PlansCompleted        int    `json:"plans_completed"`
	PlansDefaulted        int    `json:"plans_defaulted"`
	PlansTerminated       int    `json:"plans_terminated"`
	CompletionRate        string `json:"completion_rate"`
	DefaultRate           string `json:"default_rate"`
}

type planOutcomes struct {
	Opened     int
	Completed  int
	Defaulted  int
	Terminated int
}

type arrearsFigures struct {
	Arrears      string
	Revenue      string
	Ratio        string
	Over12Months string
}

func (r ReportBuild) arrearsAndPlansRows(ctx context.Context, tx pgx.Tx) (json.RawMessage, error) {
	if r.Ledger == nil {
		return json.RawMessage(reportEmptyRows), nil
	}
	report, err := r.Ledger.ArrearsReport(ctx)
	if errors.Is(err, domain.ErrNotFound) {
		return json.RawMessage(reportEmptyRows), nil
	}
	if err != nil {
		return nil, err
	}
	outcomes, err := planOutcomeCounts(ctx, tx, r.Pack, report.Period)
	if err != nil {
		return nil, err
	}
	row, err := buildArrearsAndPlansRow(r.Pack, report, outcomes)
	if err != nil {
		return nil, err
	}
	return json.Marshal([]arrearsAndPlansRow{row})
}

func buildArrearsAndPlansRow(pack *countrypack.Pack, report ArrearsReport,
	outcomes planOutcomes,
) (arrearsAndPlansRow, error) {
	figures, err := arrearsReportFigures(pack, report)
	if err != nil {
		return arrearsAndPlansRow{}, err
	}
	ended := outcomes.Completed + outcomes.Terminated
	return arrearsAndPlansRow{
		Period: report.Period, PeriodState: report.PeriodState,
		Arrears: figures.Arrears, Revenue: figures.Revenue,
		ArrearsToRevenueRatio: figures.Ratio, ArrearsOver12Months: figures.Over12Months,
		PlansOpened: outcomes.Opened, PlansCompleted: outcomes.Completed,
		PlansDefaulted: outcomes.Defaulted, PlansTerminated: outcomes.Terminated,
		CompletionRate: reportShare(int64(outcomes.Completed), int64(ended)),
		DefaultRate:    reportShare(int64(outcomes.Defaulted), int64(ended)),
	}, nil
}

func arrearsReportFigures(pack *countrypack.Pack, report ArrearsReport) (arrearsFigures, error) {
	if pack == nil || report.Currency != pack.Currency {
		return arrearsFigures{}, errors.New("arrears report currency does not match the pack")
	}
	_, arrearsMinor, err := domain.ParseMoneyInput(report.Total, pack.FractionalDigits)
	if err != nil {
		return arrearsFigures{}, fmt.Errorf("arrears report total: %w", err)
	}
	over12, err := arrearsOverDays(pack, report)
	if err != nil {
		return arrearsFigures{}, err
	}
	revenue, revenueMinor, err := arrearsReportRevenue(pack, report.RevenueByTreasuryCode)
	if err != nil {
		return arrearsFigures{}, err
	}
	return arrearsFigures{
		Arrears: report.Total, Revenue: revenue,
		Ratio:        reportShare(arrearsMinor, revenueMinor),
		Over12Months: over12,
	}, nil
}

func arrearsReportRevenue(pack *countrypack.Pack,
	amounts map[string]string,
) (string, int64, error) {
	if len(amounts) == 0 {
		return "", 0, nil
	}
	total, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, 0)
	if err != nil {
		return "", 0, err
	}
	for _, raw := range amounts {
		minor, parseErr := parseArrearsSignedMoney(raw, pack.FractionalDigits)
		if parseErr != nil {
			return "", 0, fmt.Errorf("arrears report revenue: %w", parseErr)
		}
		amount, moneyErr := domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
		if moneyErr != nil {
			return "", 0, moneyErr
		}
		total, err = total.Add(amount)
		if err != nil {
			return "", 0, err
		}
	}
	return total.String(), total.MinorUnits(), nil
}

func parseArrearsSignedMoney(raw string, scale int) (int64, error) {
	text := strings.TrimSpace(raw)
	negative := strings.HasPrefix(text, "-")
	if negative {
		text = strings.TrimPrefix(text, "-")
	}
	_, minor, err := domain.ParseMoneyInput(text, scale)
	if err != nil {
		return 0, err
	}
	if negative {
		return -minor, nil
	}
	return minor, nil
}

func arrearsOverDays(pack *countrypack.Pack, report ArrearsReport) (string, error) {
	fromDays := make(map[string]int, len(report.AgeBands))
	for _, band := range report.AgeBands {
		fromDays[band.Code] = band.FromDays
	}
	total, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, 0)
	if err != nil {
		return "", err
	}
	for _, row := range report.Stock {
		from, ok := fromDays[row.AgeBand]
		if !ok {
			return "", fmt.Errorf("arrears report stock has unknown age band %q", row.AgeBand)
		}
		if from <= reportOldArrearsDays {
			continue
		}
		_, minor, parseErr := domain.ParseMoneyInput(row.Amount, pack.FractionalDigits)
		if parseErr != nil {
			return "", fmt.Errorf("arrears report stock amount: %w", parseErr)
		}
		amount, moneyErr := domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
		if moneyErr != nil {
			return "", moneyErr
		}
		total, err = total.Add(amount)
		if err != nil {
			return "", err
		}
	}
	return total.String(), nil
}

func planOutcomeCounts(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	period string,
) (planOutcomes, error) {
	start, end, err := reportPeriodBounds(pack, period)
	if err != nil {
		return planOutcomes{}, err
	}
	var out planOutcomes
	err = tx.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE created_at >= $1 AND created_at < $2),
		count(*) FILTER (WHERE state = $3 AND updated_at >= $1 AND updated_at < $2),
		count(*) FILTER (WHERE state = $4 AND updated_at >= $1 AND updated_at < $2)
		FROM `+planTable, start, end, PlanStateCompleted, PlanStateTerminated).
		Scan(&out.Opened, &out.Completed, &out.Terminated)
	if err != nil {
		return planOutcomes{}, err
	}
	out.Defaulted = out.Terminated
	return out, nil
}

func reportPeriodBounds(pack *countrypack.Pack, period string) (time.Time, time.Time, error) {
	month, err := time.Parse(reportPeriodLayout, period)
	if err != nil || month.Format(reportPeriodLayout) != period {
		return time.Time{}, time.Time{}, errors.New("report period must use YYYY-MM")
	}
	start, _, err := pack.LocalDayBounds(period + "-01")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	next := month.AddDate(0, 1, 0).Format(reportPeriodLayout) + "-01"
	end, _, err := pack.LocalDayBounds(next)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	return start, end, nil
}

// reportShare formats a part of a whole as an exact decimal share, where
// 0.75 is seventy-five percent. An empty whole has no defined share.
func reportShare(part, whole int64) string {
	if whole <= 0 {
		return ""
	}
	return formatReportDecimal(big.NewRat(part, whole))
}

func formatReportDecimal(value *big.Rat) string {
	text := strings.TrimRight(value.FloatString(reportRateScale), "0")
	return strings.TrimSuffix(text, ".")
}
