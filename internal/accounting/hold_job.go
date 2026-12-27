package accounting

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// HoldExpiry lifts active holds whose end day has passed on the daily scheduler.
type HoldExpiry Holds

// Name identifies the job in the scheduler and the Accounting job history.
func (HoldExpiry) Name() string { return holdExpiryKind }

// RunDaily resumes an unfinished hold expiry run at its original cutoff, then
// lifts ends reached by the current pack-local day unless already finished.
func (h HoldExpiry) RunDaily(ctx context.Context, _ string) error {
	if h.Store == nil || h.Pack == nil || h.Clock == nil {
		return domain.ErrUnavailable
	}
	day, err := h.Pack.LocalDay(h.Clock.Now())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	worker, err := NewJobWorker(ctx, h.Store, h.Clock)
	if err != nil {
		return err
	}
	latest, err := scanJob(worker.db.QueryRow(ctx, "SELECT "+jobColumns+
		" FROM accounting.job_run WHERE kind=$1 ORDER BY id DESC LIMIT 1", h.Name()))
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	if latest.ID != 0 && latest.State != finished {
		if err := worker.Run(ctx, h.Name(), latest.ID, h.liftEnded); err != nil {
			return err
		}
	}
	if latest.AsOf == day {
		return nil
	}
	run, err := worker.Start(ctx, h.Name(), day, h.Pack.Edition)
	if err != nil {
		return err
	}
	return worker.Run(ctx, h.Name(), run.ID, h.liftEnded)
}

func (h HoldExpiry) liftEnded(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	after, err := jobIDCheckpoint(run.Checkpoint)
	if err != nil {
		return "", err
	}
	// Only complete statutory days expire. A mid-day end still marks
	// that day on the principal timeline.
	start, _, err := h.Pack.LocalDayBounds(run.AsOf)
	if err != nil {
		return "", err
	}
	row, err := scanHold(h.Pack, tx.QueryRow(ctx, "SELECT "+holdColumns+` FROM accounting.hold
		WHERE state='active' AND effective_to IS NOT NULL AND effective_to <= $1 AND id > $2
		ORDER BY id LIMIT 1 FOR UPDATE`, start, after))
	if errors.Is(err, domain.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	lifted, err := row.lift(ctx, tx, h.Pack, *row.EffectiveTo, accountingSource,
		"accounting-job-"+strconv.FormatInt(run.ID, 10), h.Clock.Now())
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(lifted.ID, 10), nil
}
