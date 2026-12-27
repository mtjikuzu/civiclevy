package accounting

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Periods open on first use. Check every recorded month in the year and
// require the final month itself to exist. Its lock drains concurrent posts.
func checkYearPeriods(ctx context.Context, tx pgx.Tx, d yearClose) error {
	rows, err := tx.Query(ctx, `SELECT period,state FROM accounting_period WHERE fiscal_year=$1 ORDER BY period FOR UPDATE`, d.Year)
	if err != nil {
		return err
	}
	defer rows.Close()
	lastOpen := false
	for rows.Next() {
		var month, state string
		if err := rows.Scan(&month, &state); err != nil {
			return err
		}
		if month == d.Last {
			lastOpen = state == openPeriodState
		} else if state != "closed" {
			return domain.NewConflict(domain.ReasonPeriodsNotClosed, periodPointer, "Close "+month+" before starting the fiscal year close.")
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !lastOpen {
		return domain.NewConflict(domain.ReasonPeriodsNotClosed, periodPointer, "The last period "+d.Last+" must be open.")
	}
	return nil
}

type lockedYear struct {
	yearProgress
	yearClose
}

// Each posting holds a shared lock on this row until commit. Taking the
// exclusive lock before reading totals places a racing post wholly before
// the snapshot or makes it recheck the new stage and roll back.
func lockYearClose(ctx context.Context, tx pgx.Tx, actor auth.Principal, year int) (lockedYear, error) {
	var y lockedYear
	var allowed bool
	err := tx.QueryRow(ctx, `SELECT y.fiscal_year,y.last_period,r.request_reference,y.stage,y.revision,
		r.maker=$2 AND r.office=$3 FROM fiscal_year_close y JOIN request r ON r.id=y.request_id
		WHERE y.fiscal_year=$1 AND r.state='pending_approval' FOR UPDATE OF y,r`, year, actor.ID, actor.Office).
		Scan(&y.Year, &y.Last, &y.Reference, &y.Stage, &y.Revision, &allowed)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return y, domain.NewConflict(domain.ReasonYearCloseNotOpen, "/stage", "Start the fiscal year close first.")
	case err != nil:
		return y, err
	case !allowed:
		return y, domain.ErrNotFound
	}
	return y, nil
}

func saveYearStage(ctx context.Context, tx pgx.Tx, current lockedYear, next yearStage, adjusted []byte) error {
	tag, err := tx.Exec(ctx, `UPDATE fiscal_year_close SET stage=$4,revision=revision+1,adjusted=$5
		WHERE fiscal_year=$1 AND stage=$2 AND revision=$3`, current.Year, current.Stage, current.Revision, next.Stage, adjusted)
	if err == nil && tag.RowsAffected() != 1 {
		return revisionConflict()
	}
	return err
}

func adjustmentPeriod(ctx context.Context, tx pgx.Tx, reference *string) (string, error) {
	if reference == nil {
		return "", nil
	}
	var period string
	err := tx.QueryRow(ctx, `SELECT y.last_period FROM fiscal_year_close y JOIN request r ON r.id=y.request_id
		JOIN accounting_period p ON p.period=y.last_period
		WHERE r.request_reference=$1 AND r.state='pending_approval' AND y.stage='adjusting' AND p.state='open'
		FOR SHARE OF y,r`, *reference).Scan(&period)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.NewConflict(domain.ReasonYearCloseNotOpen, "/year_end_adjustment", "Use a fiscal year close that is accepting adjustments.")
	}
	return period, err
}

func readYearClose(ctx context.Context, tx pgx.Tx, key string) (yearReport, error) {
	var r yearReport
	err := tx.QueryRow(ctx, `SELECT y.fiscal_year,y.last_period,r.request_reference,y.stage,y.revision,
		y.pre_close,encode(y.pre_close_sha256,'hex'),y.adjusted,coalesce(encode(y.adjusted_sha256,'hex'),'')
		FROM fiscal_year_close y JOIN request r ON r.id=y.request_id WHERE y.fiscal_year::text=$1`, key).
		Scan(&r.Year, &r.Last, &r.Reference, &r.Stage, &r.Revision, &r.Pre, &r.PreHash, &r.Adjusted, &r.AdjustedHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return yearReport{}, domain.ErrNotFound
	}
	return r, err
}

func insertYearClose(ctx context.Context, tx pgx.Tx, d yearClose, requestID int64, snapshot []byte) error {
	tag, err := tx.Exec(ctx, `INSERT INTO fiscal_year_close (fiscal_year,last_period,request_id,pre_close)
		VALUES ($1,$2,$3,$4) ON CONFLICT (fiscal_year) DO NOTHING`, d.Year, d.Last, requestID, snapshot)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return revisionConflict()
	}
	return nil
}
