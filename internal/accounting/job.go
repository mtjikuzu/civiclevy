package accounting

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
)

const (
	claimed  = "claimed"
	running  = "running"
	stopped  = "stopped"
	finished = "finished"
)

// JobRun pins the inputs shared by every attempt at one Accounting job.
type JobRun struct {
	ID          int64      `json:"id"`
	Kind        string     `json:"kind"`
	AsOf        string     `json:"as_of"`
	Cutoff      time.Time  `json:"cutoff"`
	PackVersion string     `json:"pack_version"`
	State       string     `json:"state"`
	Processed   int64      `json:"processed"`
	Failed      int64      `json:"failed"`
	Checkpoint  string     `json:"checkpoint"`
	StartedAt   time.Time  `json:"started_at"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
	Revision    int        `json:"revision"`
}

func (r JobRun) transition(next string) (JobRun, error) {
	allowed := map[string][]string{
		claimed: {running}, running: {stopped, finished}, stopped: {running},
	}
	for _, state := range allowed[r.State] {
		if state == next {
			r.State = next
			r.Revision++
			return r, nil
		}
	}
	return r, domain.NewConflict(domain.ReasonInvalidState, "/state", "Invalid job transition.")
}

// JobItem applies one item strictly after the checkpoint in the supplied
// transaction. Return its stable key, an empty key at end of input, or
// ErrStopJob to pause before the next item. Errors roll back the item.
type JobItem func(context.Context, pgx.Tx, JobRun) (string, error)

// ErrStopJob requests a resumable stop without recording a failed attempt.
var ErrStopJob = errors.New("accounting job stopped")

// JobWorker runs on a bounded pool isolated from the HTTP and delivery pools.
type JobWorker struct {
	db    *Store
	clock clock.Clock
}

// NewJobWorker reserves capacity for an item and an independent heartbeat.
// Cancel the worker lifetime context to close the pool.
func NewJobWorker(ctx context.Context, db *Store, c clock.Clock) (*JobWorker, error) {
	pool, err := db.WorkerPool(ctx, 2)
	if err != nil {
		return nil, err
	}
	return &JobWorker{db: pool, clock: c}, nil
}

// Start reserves the kind before returning a durable run to the scheduler.
func (w *JobWorker) Start(ctx context.Context, kind, asOf, packVersion string) (JobRun, error) {
	var run JobRun
	err := w.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		now := w.clock.Now()
		if err := stopExpired(ctx, tx, kind, now); err != nil {
			return err
		}
		var err error
		run, err = insertJob(ctx, tx, kind, asOf, packVersion, now, nil)
		return err
	})
	return run, err
}

func (r JobRun) leaseKey() jobs.Key {
	return jobs.Key{Job: "accounting", Scope: strconv.FormatInt(r.ID, 10), Window: r.Cutoff}
}

func stopExpired(ctx context.Context, tx pgx.Tx, kind string, now time.Time) error {
	run, err := runningJob(ctx, tx, kind)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	expired, err := jobs.FenceExpired(ctx, tx, run.leaseKey(), now)
	if err != nil {
		return err
	}
	if !expired {
		return jobRunning()
	}
	return changeJob(ctx, tx, &run, stopped, now)
}

func jobRunning() error {
	return domain.NewConflict(domain.ReasonJobRunning, "/kind", "A job of this kind is already active.")
}

// Run takes or resumes one run. The durable ID distinguishes intentional
// repeats on the same day. Only the matching kind may process its items.
func (w *JobWorker) Run(ctx context.Context, kind string, id int64, item JobItem) error {
	run, err := loadJob(ctx, w.db, id)
	if err != nil {
		return err
	}
	if run.Kind != kind {
		return domain.ErrNotFound
	}
	if run.State == finished {
		return domain.NewConflict(domain.ReasonInvalidState, "/state", "Job already finished.")
	}
	lease, err := jobs.Claim(ctx, w.db, w.clock, run.leaseKey(), run.Cutoff)
	if err != nil {
		return err
	}
	if lease == nil {
		return jobRunning()
	}
	return lease.Run(ctx, func(ctx context.Context) error {
		return w.process(ctx, lease, id, item)
	})
}

func (w *JobWorker) process(ctx context.Context, lease *jobs.Lease, id int64, item JobItem) error {
	var run JobRun
	err := w.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := lease.Guard(ctx, tx); err != nil {
			return err
		}
		// Reload after taking the fence. The previous owner may have
		// committed a checkpoint between our first read and the claim.
		var err error
		run, err = loadJob(ctx, tx, id)
		if err != nil {
			return err
		}
		if run.State == running {
			// Only an expired claim can be taken from a running worker.
			if err := changeJob(ctx, tx, &run, stopped, w.clock.Now()); err != nil {
				return err
			}
		}
		return changeJob(ctx, tx, &run, running, w.clock.Now())
	})
	if err != nil {
		return err
	}
	for run.State == running {
		next, err := w.step(ctx, lease, run, item)
		if err != nil {
			return errors.Join(err, w.stop(ctx, lease, run, err))
		}
		run = next
	}
	return nil
}

func (w *JobWorker) step(ctx context.Context, lease *jobs.Lease, run JobRun, item JobItem) (JobRun, error) {
	// The final account scan uses repeatable read. A concurrent history
	// append (e.g. period opening) can move the audit head before the
	// deferred history trigger runs at commit. Replay the whole aborted
	// transaction from the committed checkpoint under the same lease.
	const maxFinishRetries = 4
	for retry := 0; ; retry++ {
		next, err := w.stepOnce(ctx, lease, run, item)
		if err == nil || retry == maxFinishRetries || !snapshotFinishConflict(next, err) {
			return next, err
		}
		select {
		case <-ctx.Done():
			return run, ctx.Err()
		case <-time.After(5 * time.Millisecond << retry):
		}
	}
}

func snapshotFinishConflict(next JobRun, err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return next.Kind == accountSnapshotsKind && next.State == finished && ok && pgErr.Code == "40001"
}

func (w *JobWorker) stepOnce(ctx context.Context, lease *jobs.Lease, run JobRun, item JobItem) (JobRun, error) {
	err := w.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		key, err := item(ctx, tx, run)
		if err != nil {
			return err
		}
		if key == "" {
			if err := lease.Guard(ctx, tx); err != nil {
				return err
			}
			return changeJob(ctx, tx, &run, finished, w.clock.Now())
		}
		if key == run.Checkpoint {
			return errors.New("job checkpoint did not advance")
		}
		if err := lease.Advance(ctx, tx); err != nil {
			return err
		}
		return advanceJob(ctx, tx, &run, key)
	})
	return run, err
}

func (w *JobWorker) stop(ctx context.Context, lease *jobs.Lease, run JobRun, cause error) error {
	if errors.Is(cause, jobs.ErrLost) {
		return nil
	}
	return w.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := lease.Guard(ctx, tx); err != nil {
			return err
		}
		if !errors.Is(cause, ErrStopJob) {
			run.Failed++
		}
		if err := changeJob(ctx, tx, &run, stopped, w.clock.Now()); err != nil {
			return err
		}
		if failure, ok := errors.AsType[*failedImportCheck](cause); ok {
			return failure.report.saveComparison(ctx, tx)
		}
		return nil
	})
}
