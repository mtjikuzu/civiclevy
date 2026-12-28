package accounting

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	closedPeriodState = "closed"
	periodOpenState   = "period_open"
)

// ArrearsReportQuery is Accounting's published query for the latest complete
// arrears report and the revenue its period closed with. It never writes or
// recomputes a report.
type ArrearsReportQuery struct {
	Store *Store
	Pack  *countrypack.Pack
}

// ArrearsReport is the latest complete arrears report with the revenue of its
// reporting period by treasury code. Revenue is absent while the period is open.
type ArrearsReport struct {
	ReportView
	Period                string            `json:"period"`
	PeriodState           string            `json:"period_state"`
	RevenueByTreasuryCode map[string]string `json:"revenue_by_treasury_code,omitempty"`
}

// ArrearsReport returns the latest complete arrears report as the HTTP read
// does, together with the revenue that its period's close totals carry.
func (q ArrearsReportQuery) ArrearsReport(ctx context.Context) (ArrearsReport, error) {
	if q.Store == nil || q.Pack == nil {
		return ArrearsReport{}, ErrBalanceUnavailable
	}
	var result ArrearsReport
	err := q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		report, err := latestReportView(ctx, tx, q.Pack, reportKindArrears)
		if err != nil {
			return err
		}
		result = ArrearsReport{ReportView: report, Period: report.FlowMonth, PeriodState: periodOpenState}
		totals, closed, err := readClosedPeriodTotals(ctx, tx, report.FlowMonth)
		if err != nil || !closed {
			return err
		}
		result.PeriodState = closedPeriodState
		if totals == nil {
			return nil
		}
		result.RevenueByTreasuryCode, err = revenueByTreasuryCode(q.Pack, totals)
		return err
	})
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return ArrearsReport{}, domain.ErrNotFound
		}
		return ArrearsReport{}, balanceFailure(err)
	}
	return result, nil
}

// readClosedPeriodTotals reads the period's close totals from its period_closed
// event. A period that is not closed, or has no period row, is still open here.
func readClosedPeriodTotals(ctx context.Context, tx pgx.Tx, period string) (map[string]TreasuryTotal, bool, error) {
	var state string
	err := tx.QueryRow(ctx, `SELECT coalesce((SELECT state FROM accounting_period WHERE period=$1), $2)`,
		period, openPeriodState).Scan(&state)
	if err != nil {
		return nil, false, err
	}
	if state != closedPeriodState {
		return nil, false, nil
	}
	var raw []byte
	err = tx.QueryRow(ctx, `SELECT data FROM accounting.outbox
		WHERE event_type=$1 AND subject=$2
		ORDER BY revision DESC, sequence DESC LIMIT 1`, periodClosedEventType, period).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	totals, err := parseClosedPeriodTotals(raw)
	return totals, true, err
}

func parseClosedPeriodTotals(raw []byte) (map[string]TreasuryTotal, error) {
	var payload struct {
		Totals map[string]TreasuryTotal `json:"totals_by_treasury_code"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return payload.Totals, nil
}

func revenueByTreasuryCode(pack *countrypack.Pack, totals map[string]TreasuryTotal) (map[string]string, error) {
	codes := revenueTreasuryCodes(pack)
	revenue := make(map[string]string, len(codes))
	for code, total := range totals {
		if !codes[code] {
			continue
		}
		amount, err := revenueAmount(pack, total)
		if err != nil {
			return nil, err
		}
		revenue[code] = amount
	}
	return revenue, nil
}

func revenueTreasuryCodes(pack *countrypack.Pack) map[string]bool {
	codes := make(map[string]bool)
	for _, account := range pack.Accounting.Chart {
		if account.Leaf && account.Class == "revenue" {
			codes[account.GFSCode] = true
		}
	}
	return codes
}

func revenueAmount(pack *countrypack.Pack, total TreasuryTotal) (string, error) {
	credit, err := pack.Money(total.Credit)
	if err != nil {
		return "", err
	}
	debit, err := pack.Money(total.Debit)
	if err != nil {
		return "", err
	}
	net, err := credit.Sub(debit)
	if err != nil {
		return "", err
	}
	return net.String(), nil
}
