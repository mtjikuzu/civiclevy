package accounting

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const periodOpening = "period_opening"

// RunPeriodOpenings catches up on startup, then wakes at local month
// boundaries independently of the UTC daily maintenance schedule.
func RunPeriodOpenings(ctx context.Context, db *Store, pack *countrypack.Pack, c clock.Clock, logger *slog.Logger) {
	for ctx.Err() == nil {
		next, err := OpenCurrentPeriod(ctx, db, pack, c)
		delay := next.Sub(c.Now())
		if err != nil {
			logger.ErrorContext(ctx, "accounting period opening failed", slog.Any("error", err))
			delay = time.Minute
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// OpenCurrentPeriod runs one month as a single checkpointed item. Return
// the next pack-local boundary so a restart never shifts the schedule.
func OpenCurrentPeriod(ctx context.Context, db *Store, pack *countrypack.Pack, c clock.Clock) (time.Time, error) {
	day, err := pack.LocalDay(c.Now())
	if err != nil {
		return time.Time{}, err
	}
	// Release the bounded pool while the scheduler sleeps between months.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w, err := NewJobWorker(ctx, db, c)
	if err != nil {
		return time.Time{}, err
	}
	first := day[:7] + "-01"
	run, err := scanJob(w.db.QueryRow(ctx, "SELECT "+jobColumns+
		" FROM accounting.job_run WHERE kind=$1 ORDER BY id DESC LIMIT 1", periodOpening))
	if errors.Is(err, domain.ErrNotFound) || (err == nil && run.State == finished && run.AsOf != first) {
		run, err = w.Start(ctx, periodOpening, first, pack.Edition)
	}
	if err != nil {
		return time.Time{}, err
	}
	if run.State != finished {
		err = w.Run(ctx, periodOpening, run.ID, func(ctx context.Context, tx pgx.Tx, r JobRun) (string, error) {
			if r.Checkpoint != "" {
				return "", nil
			}
			return openPeriod(ctx, tx, pack, r.AsOf, r.Cutoff)
		})
		if err != nil {
			return time.Time{}, err
		}
	}
	// A recovered run can belong to the previous month. In that case
	// its next boundary is already due, so the loop catches up immediately.
	date, err := time.Parse(time.DateOnly, run.AsOf)
	if err != nil {
		return time.Time{}, err
	}
	next, _, err := pack.LocalDayBounds(date.AddDate(0, 1, 0).Format(time.DateOnly))
	return next, err
}
