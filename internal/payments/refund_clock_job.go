package payments

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// RefundClock closes open refund clock pauses whose cause has ended.
type RefundClock struct {
	Store *Store
	Pack  *countrypack.Pack
	Clock clock.Clock
}

// Name identifies the job in the scheduler and the Payments job history.
func (RefundClock) Name() string { return JobRefundClock }

// RunDaily closes pauses whose pack answer window has ended.
func (j RefundClock) RunDaily(ctx context.Context, _ string) error {
	if j.Store == nil || j.Pack == nil || j.Clock == nil {
		return domain.ErrUnavailable
	}
	worker, err := NewJobWorker(ctx, j.Store, j.Clock)
	if err != nil {
		return err
	}
	now := j.Clock.Now().UTC().Truncate(time.Microsecond)
	run, err := worker.Start(ctx, j.Name(), now)
	if err != nil {
		return err
	}
	return worker.Run(ctx, j.Name(), run.ID, j.closeEnded)
}

func (j RefundClock) closeEnded(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	afterID, err := pauseCheckpoint(run.Checkpoint)
	if err != nil {
		return "", err
	}
	row, found, err := lockNextOpenPause(ctx, tx, afterID)
	if err != nil || !found {
		return "", err
	}
	next := strconv.FormatInt(row.ID, 10)
	closing, err := pauseClosingInstant(j.Pack, row.OpenedAt, j.Pack.Payments.Refunds.InformationRequestDays)
	if err != nil {
		return "", err
	}
	if !run.Cutoff.After(closing) {
		return next, nil
	}
	updated, closed, err := closeRefundClockPause(ctx, tx, row.ID, closing)
	if err != nil {
		return "", err
	}
	if !closed {
		return next, nil
	}
	before := RefundClockPause{Reason: row.Reason, OpenedAt: row.OpenedAt}
	jobRun := strconv.FormatInt(run.ID, 10)
	return next, writeRefundClockPauseHistory(ctx, tx, refundClockHistoryChange{
		claim: row.ClaimReference, action: refundClockPauseClosedAction, pause: updated,
		previous: &before, pack: j.Pack.Edition, at: run.Cutoff, jobRun: jobRun,
		correlation: "payments-job-" + jobRun,
	})
}

func pauseCheckpoint(checkpoint string) (int64, error) {
	if checkpoint == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(checkpoint, 10, 64)
	if err != nil || id < 0 {
		return 0, fmt.Errorf("payments refund clock checkpoint %q is invalid", checkpoint)
	}
	return id, nil
}

func pauseClosingInstant(pack *countrypack.Pack, openedAt time.Time, days int) (time.Time, error) {
	if pack == nil || days < 1 {
		return time.Time{}, domain.ErrUnavailable
	}
	openedDay, err := pack.LocalDay(openedAt)
	if err != nil {
		return time.Time{}, err
	}
	date, err := time.Parse(time.DateOnly, openedDay)
	if err != nil {
		return time.Time{}, err
	}
	closingDay := date.AddDate(0, 0, days-1).Format(time.DateOnly)
	_, closingEnd, err := pack.LocalDayBounds(closingDay)
	return closingEnd, err
}
