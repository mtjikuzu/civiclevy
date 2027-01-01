package payments

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
)

const (
	jobStateClaimed  = "claimed"
	jobStateRunning  = "running"
	jobStateStopped  = "stopped"
	jobStateFinished = "finished"
	jobLeaseJob      = "payments"
)

// Registered Payments background job kinds.
const (
	JobSurgeWatch              = "surge_watch"
	JobRefundHoldResolution    = "refund_hold_resolution"
	JobBankLineMatching        = "bank_line_matching"
	JobReportBuild             = "report_build"
	JobInstructionAnswerAlert  = "instruction_answer_alert"
	JobPayoutAccountCooling    = "payout_account_cooling"
	JobTouristExpiry           = "tourist_expiry"
	JobRefundClock             = "refund_clock"
	JobLiabilityBackfill       = "liability_backfill"
	JobBulkTouristClaims       = "bulk_tourist_claims"
	JobAssessmentRefunds       = "assessment_refunds"
	JobRefundRiskScoring       = "refund_risk_scoring"
	JobOrderExpiry             = "order_expiry"
	JobPlanWatch               = "plan_watch"
	JobEnrichmentTimeout       = "enrichment_timeout"
	JobProviderSettlementWatch = "provider_settlement_watch"
	JobLedgerParity            = "ledger_parity"
	JobPayoutHandoff           = "payout_handoff"
	JobClosureRefundReadback   = "closure_refund_readback"
)

// JobRun is one durable Payments background job attempt. Its lease lives in
// the shared core job table; cutoff and checkpoint belong to Payments.
type JobRun struct {
	ID         int64      `json:"id"`
	Kind       string     `json:"kind"`
	Cutoff     time.Time  `json:"cutoff"`
	State      string     `json:"state"`
	Processed  int64      `json:"processed"`
	Failed     int64      `json:"failed"`
	Checkpoint string     `json:"checkpoint"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Revision   int        `json:"revision"`
}

func (r JobRun) transition(next string, at time.Time) (JobRun, error) {
	if !jobTransitionAllowed(r.State, next) {
		return r, domain.NewConflict(domain.ReasonInvalidState, "/state", "Invalid Payments job transition.")
	}
	r.State = next
	r.Revision++
	if next == jobStateFinished {
		finished := at
		r.FinishedAt = &finished
	}
	return r, nil
}

func jobTransitionAllowed(from, to string) bool {
	switch from {
	case jobStateClaimed:
		return to == jobStateRunning || to == jobStateStopped
	case jobStateRunning:
		return to == jobStateStopped || to == jobStateFinished
	case jobStateStopped:
		return to == jobStateRunning
	default:
		return false
	}
}

func (r JobRun) leaseKey() jobs.Key {
	return jobs.Key{Job: jobLeaseJob, Scope: strconv.FormatInt(r.ID, 10), Window: r.Cutoff}
}

// JobItem applies one item strictly after the run's committed checkpoint in
// the supplied transaction. Return its stable key, an empty key at the end of
// input, or ErrStopJob to pause before the next item.
type JobItem func(context.Context, pgx.Tx, JobRun) (string, error)

// ErrStopJob asks for a resumable stop without recording a failed attempt.
var ErrStopJob = errors.New("payments job stopped")

// JobWorker runs Payments items on a bounded pool isolated from interactive
// traffic. A run holds one lease in the shared runner and one local job row.
type JobWorker struct {
	db    *Store
	clock clock.Clock
}

// NewJobWorker reserves capacity for an item and an independent heartbeat.
func NewJobWorker(ctx context.Context, db *Store, c clock.Clock) (*JobWorker, error) {
	if db == nil {
		return nil, errors.New("payments job worker requires a database")
	}
	if c == nil {
		return nil, errors.New("payments job worker requires a clock")
	}
	pool, err := db.WorkerPool(ctx, 2)
	if err != nil {
		return nil, err
	}
	return &JobWorker{db: pool, clock: c}, nil
}

// Start creates one run after retiring an expired active run of the same kind.
// A claimed or running run of the kind makes Start return 409 job_running.
func (w *JobWorker) Start(ctx context.Context, kind string, cutoff time.Time) (JobRun, error) {
	var run JobRun
	err := w.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		now := w.clock.Now().UTC()
		if err := w.stopExpired(ctx, tx, kind, now); err != nil {
			return err
		}
		inserted, err := insertJobRun(ctx, tx, kind, cutoff.UTC(), now)
		if err != nil {
			return err
		}
		run = inserted
		return nil
	})
	return run, err
}

func (w *JobWorker) stopExpired(ctx context.Context, tx pgx.Tx, kind string, now time.Time) error {
	run, err := loadActiveJob(ctx, tx, kind)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var expired bool
	if run.State == jobStateClaimed {
		expired, err = jobs.FenceClaim(ctx, tx, run.leaseKey(), run.StartedAt, now)
	} else {
		expired, err = jobs.FenceExpired(ctx, tx, run.leaseKey(), now)
	}
	if err != nil {
		return err
	}
	if !expired {
		return jobRunning()
	}
	return changeJobState(ctx, tx, &run, jobStateStopped, now)
}

func jobRunning() error {
	return domain.NewConflict(domain.ReasonJobRunning, "/kind", "A Payments job of this kind is already active.")
}

// Run claims or resumes one run and processes its items until the input is
// exhausted, the item asks to stop, an item fails or another worker takes over.
func (w *JobWorker) Run(ctx context.Context, kind string, id int64, item JobItem) error {
	run, err := loadJobRun(ctx, w.db, id)
	if err != nil {
		return err
	}
	if run.Kind != kind {
		return domain.ErrNotFound
	}
	if run.State == jobStateFinished {
		return domain.NewConflict(domain.ReasonInvalidState, "/state", "Payments job already finished.")
	}
	lease, err := jobs.Claim(ctx, w.db, w.clock, run.leaseKey(), run.Cutoff)
	if err != nil {
		return err
	}
	if lease == nil {
		return jobRunning()
	}
	return lease.Run(ctx, func(work context.Context) error {
		return w.process(work, lease, id, item)
	})
}

func (w *JobWorker) process(ctx context.Context, lease *jobs.Lease, id int64, item JobItem) error {
	var run JobRun
	err := w.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := lease.Guard(ctx, tx); err != nil {
			return err
		}
		loaded, err := loadJobRun(ctx, tx, id)
		if err != nil {
			return err
		}
		run = loaded
		now := w.clock.Now().UTC()
		if run.State == jobStateRunning {
			if err := changeJobState(ctx, tx, &run, jobStateStopped, now); err != nil {
				return err
			}
		}
		return changeJobState(ctx, tx, &run, jobStateRunning, now)
	})
	if err != nil {
		return err
	}
	for run.State == jobStateRunning {
		next, err := w.step(ctx, lease, run, item)
		if err != nil {
			return errors.Join(err, w.stop(ctx, lease, run, err))
		}
		run = next
	}
	return nil
}

func (w *JobWorker) step(ctx context.Context, lease *jobs.Lease, run JobRun, item JobItem) (JobRun, error) {
	next := run
	err := w.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		key, err := item(ctx, tx, run)
		if err != nil {
			return err
		}
		if key == "" {
			if err := lease.Guard(ctx, tx); err != nil {
				return err
			}
			return changeJobState(ctx, tx, &next, jobStateFinished, w.clock.Now().UTC())
		}
		if key == run.Checkpoint {
			return errors.New("job checkpoint did not advance")
		}
		if err := lease.Advance(ctx, tx); err != nil {
			return err
		}
		return advanceCheckpoint(ctx, tx, &next, key)
	})
	return next, err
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
		return changeJobState(ctx, tx, &run, jobStateStopped, w.clock.Now().UTC())
	})
}
