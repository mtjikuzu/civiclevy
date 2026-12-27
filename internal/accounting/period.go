package accounting

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	periodKind      = "accounting_period"
	openPeriodState = "open"
)

// Period identifies a posting month and its fiscal year by ending year.
type Period struct {
	Period     string `json:"period"`
	FiscalYear int    `json:"fiscal_year"`
	State      string `json:"state"`
	Revision   int    `json:"revision"`
}

func fiscalYear(date time.Time, start time.Month) int {
	if start != time.January && date.Month() >= start {
		return date.Year() + 1
	}
	return date.Year()
}

// First posting and month start race on the same key. Only the winner
// records the opening. A later attempt never changes an existing month.
func openPeriod(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, day string, at time.Time) (string, error) {
	date, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return "", err
	}
	month := date.Format("2006-01")
	start := pack.Accounting.Vouchers.FiscalYearStartMonth
	year := fiscalYear(date, start)
	tag, err := tx.Exec(ctx, `INSERT INTO accounting_period (period, fiscal_year)
		VALUES ($1,$2) ON CONFLICT (period) DO NOTHING`, month, year)
	if err != nil || tag.RowsAffected() == 0 {
		return month, err
	}
	writer := audit.NewWriter(clock.NewFixedClock(at))
	err = writer.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target: month, TargetKind: periodKind, TargetRevision: 1, Action: "period_opened",
		Actor: "accounting", Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
		NextState: openPeriodState, CorrelationReference: "period-" + month,
		Metadata: map[string]any{packVersionKey: pack.Edition, "fiscal_year": year, "fiscal_year_start_month": start},
	})
	return month, err
}

func readPeriod(ctx context.Context, tx pgx.Tx, month string) (Period, error) {
	var p Period
	err := tx.QueryRow(ctx, `SELECT period, fiscal_year, state, revision
		FROM accounting_period WHERE period=$1`, month).Scan(&p.Period, &p.FiscalYear, &p.State, &p.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return Period{}, domain.ErrNotFound
	}
	return p, err
}
