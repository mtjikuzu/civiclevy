package payments

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const touristClaimBatchPollInterval = 10 * time.Millisecond

// BulkTouristClaims validates queued claim batch rows one at a time and turns
// each valid row into a tourist claim.
type BulkTouristClaims struct {
	Store    *Store
	Pack     *countrypack.Pack
	Clock    clock.Clock
	Registry RegistryFacts
}

// Name identifies the job in the scheduler and Payments job history.
func (BulkTouristClaims) Name() string { return JobBulkTouristClaims }

func (j BulkTouristClaims) available() error {
	if j.Store == nil || j.Pack == nil || j.Clock == nil || j.Registry == nil {
		return domain.ErrUnavailable
	}
	return nil
}

// RunDaily processes every pending claim batch row until none remain.
func (j BulkTouristClaims) RunDaily(ctx context.Context, _ string) error {
	if err := j.available(); err != nil {
		return err
	}
	workerCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	worker, err := NewJobWorker(workerCtx, j.Store, j.Clock)
	if err != nil {
		return err
	}
	defer worker.db.Close()
	return j.runPendingRuns(ctx, worker)
}

func (j BulkTouristClaims) runPendingRuns(ctx context.Context, worker *JobWorker) error {
	for {
		pending, err := hasPendingTouristClaimBatchRow(ctx, j.Store)
		if err != nil {
			return err
		}
		if !pending {
			return nil
		}
		if err := j.startBatchRun(ctx, worker); err != nil {
			return err
		}
	}
}

func (j BulkTouristClaims) startBatchRun(ctx context.Context, worker *JobWorker) error {
	run, err := worker.Start(ctx, j.Name(), j.Clock.Now().UTC())
	if err != nil {
		if !isJobRunningConflict(err) {
			return err
		}
		return waitForActiveBatchRun(ctx, j.Store, j.Name())
	}
	return worker.Run(ctx, j.Name(), run.ID, j.processNext)
}

// ProcessPending starts one run if the job slot is free and returns without
// error when another run is already active.
func (s *TouristClaimBatchService) ProcessPending(ctx context.Context) error {
	if err := s.available(); err != nil {
		return err
	}
	job := BulkTouristClaims{Store: s.store, Pack: s.pack, Clock: s.clock, Registry: s.registry}
	if err := job.available(); err != nil {
		return err
	}
	workerCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	worker, err := NewJobWorker(workerCtx, job.Store, job.Clock)
	if err != nil {
		return err
	}
	defer worker.db.Close()
	pending, err := hasPendingTouristClaimBatchRow(ctx, job.Store)
	if err != nil || !pending {
		return err
	}
	run, err := worker.Start(ctx, job.Name(), job.Clock.Now().UTC())
	if err != nil {
		if isJobRunningConflict(err) {
			return nil
		}
		return err
	}
	return worker.Run(ctx, job.Name(), run.ID, job.processNext)
}

func isJobRunningConflict(err error) bool {
	fields, ok := api.ConflictFields(err)
	return ok && fields[0].Reason == string(domain.ReasonJobRunning)
}

func waitForActiveBatchRun(ctx context.Context, db *Store, kind string) error {
	ticker := time.NewTicker(touristClaimBatchPollInterval)
	defer ticker.Stop()
	for {
		active, err := hasActiveTouristClaimBatchRun(ctx, db, kind)
		if err != nil {
			return err
		}
		if !active {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func parseBatchCheckpoint(checkpoint string) (int64, error) {
	if checkpoint == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(checkpoint, 10, 64)
	if err != nil || id < 0 {
		return 0, errors.New("payments bulk tourist claims checkpoint is invalid")
	}
	return id, nil
}

func (j BulkTouristClaims) processNext(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	afterID, err := parseBatchCheckpoint(run.Checkpoint)
	if err != nil {
		return "", err
	}
	row, found, err := nextPendingTouristClaimBatchRow(ctx, tx, afterID)
	if err != nil || !found {
		return "", err
	}
	if err := j.processBatchRow(ctx, tx, run, row); err != nil {
		return "", err
	}
	return strconv.FormatInt(row.ID, 10), nil
}

func (j BulkTouristClaims) processBatchRow(ctx context.Context, tx pgx.Tx, run JobRun,
	row pendingTouristClaimBatchRow,
) error {
	at := j.Clock.Now().UTC().Truncate(time.Microsecond)
	request, ok := decodeTouristClaimBatchRow(row.Input)
	if !ok {
		return completeTouristClaimBatchRow(ctx, tx, row, false, "",
			[]api.FieldError{touristClaimBatchRowIssue()}, at)
	}
	input, issues, err := validateTouristClaim(j.Pack, request)
	if err != nil {
		return err
	}
	if len(issues) == 0 {
		issues, err = checkSellerRegistrations(ctx, j.Registry, input.Invoices)
		if err != nil {
			return err
		}
	}
	if len(issues) > 0 {
		return completeTouristClaimBatchRow(ctx, tx, row, false, "", issues, at)
	}
	nested, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	issuer := touristClaimIssuer{pack: j.Pack, clock: j.Clock, writer: audit.NewWriter(j.Clock)}
	claim, issueErr := issueTouristClaim(ctx, nested, issuer, input, batchIssueMeta(run, row.Uploader))
	if issueErr != nil {
		if rollbackErr := nested.Rollback(ctx); rollbackErr != nil {
			return errors.Join(issueErr, rollbackErr)
		}
		if fields, ok := api.ConflictFields(issueErr); ok {
			return completeTouristClaimBatchRow(ctx, tx, row, false, "", fields, at)
		}
		return issueErr
	}
	if err := nested.Commit(ctx); err != nil {
		return err
	}
	return completeTouristClaimBatchRow(ctx, tx, row, true, claim.Reference, nil, at)
}

func batchIssueMeta(run JobRun, uploader string) touristClaimIssueMeta {
	runID := strconv.FormatInt(run.ID, 10)
	return touristClaimIssueMeta{
		actor: domain.PrincipalID(Source), channel: audit.ChannelService,
		correlation: "payments-job-" + runID, jobRun: runID, owner: uploader,
	}
}
