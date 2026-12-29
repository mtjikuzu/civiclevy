package payments

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const testJobKind = "example"

func jobTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	url := storetest.MigratedURL(t)
	st, err := OpenStore(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	return st, url
}

func newJobWorker(t *testing.T, st *Store, at time.Time) *JobWorker {
	t.Helper()
	worker, err := NewJobWorker(t.Context(), st, clock.NewFixedClock(at))
	if err != nil {
		t.Fatal(err)
	}
	return worker
}

func startJobRun(ctx context.Context, t *testing.T, worker *JobWorker, cutoff time.Time) JobRun {
	t.Helper()
	run, err := worker.Start(ctx, testJobKind, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func requireJobRunning(t *testing.T, err error) {
	t.Helper()
	fields, ok := api.ConflictFields(err)
	if !ok || api.Status(err) != http.StatusConflict || len(fields) == 0 ||
		fields[0].Reason != string(domain.ReasonJobRunning) {
		t.Fatalf("expected 409 job_running, got %v (%v)", err, fields)
	}
}

func createJobEffectTable(t *testing.T, url string) {
	t.Helper()
	admin, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	_, err = admin.Exec(t.Context(), `CREATE TABLE payments.job_effect (item integer PRIMARY KEY);
		GRANT INSERT, SELECT ON payments.job_effect TO civiclevy_payments_runtime`)
	if closeErr := admin.Close(t.Context()); closeErr != nil && err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
}

// The checkpoint key deliberately differs from the item count so repeating or
// skipping an item fails the primary key or leaves a gap.
func jobExampleItem(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	n := 0
	if run.Checkpoint != "" {
		if _, err := fmt.Sscanf(run.Checkpoint, "key-%d", &n); err != nil {
			return "", err
		}
	}
	if n == 10 {
		return "", nil
	}
	if _, err := tx.Exec(ctx, "INSERT INTO payments.job_effect VALUES ($1)", n+1); err != nil {
		return "", err
	}
	return fmt.Sprintf("key-%d", n+1), nil
}

func jobEffectCount(ctx context.Context, t *testing.T, st *Store) int {
	t.Helper()
	var count int
	if err := st.QueryRow(ctx, "SELECT count(*) FROM payments.job_effect").Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestPaymentsJobResumesAfterCheckpointWithoutRepeating(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, url := jobTestStore(t)
	createJobEffectTable(t, url)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	worker := newJobWorker(t, st, now)
	run := startJobRun(ctx, t, worker, now)
	if run.State != jobStateClaimed || !run.Cutoff.Equal(now) {
		t.Fatalf("started run = %+v", run)
	}
	stopJobAtCheckpointFour(ctx, t, st, worker, run)
	finished := finishResumedJob(ctx, t, st, worker, run)
	assertResumedRunLeaseAndRestart(ctx, t, st, worker, run, finished, now)
}

func stopJobAtCheckpointFour(ctx context.Context, t *testing.T, st *Store, worker *JobWorker, run JobRun) {
	t.Helper()
	stopping := func(ctx context.Context, tx pgx.Tx, current JobRun) (string, error) {
		if current.Processed == 4 {
			return "", ErrStopJob
		}
		return jobExampleItem(ctx, tx, current)
	}
	if err := worker.Run(ctx, testJobKind, run.ID, stopping); !errors.Is(err, ErrStopJob) {
		t.Fatalf("stopped run error = %v", err)
	}
	stopped, err := loadJobRun(ctx, st, run.ID)
	if err != nil || stopped.State != jobStateStopped || stopped.Processed != 4 ||
		stopped.Failed != 0 || stopped.Checkpoint != "key-4" || stopped.FinishedAt != nil {
		t.Fatalf("stopped run = %+v, %v", stopped, err)
	}
	if got := jobEffectCount(ctx, t, st); got != 4 {
		t.Fatalf("effects after stop = %d, want 4", got)
	}
}

func finishResumedJob(ctx context.Context, t *testing.T, st *Store, worker *JobWorker, run JobRun) JobRun {
	t.Helper()
	if err := worker.Run(ctx, testJobKind, run.ID, jobExampleItem); err != nil {
		t.Fatalf("resume: %v", err)
	}
	finished, err := loadJobRun(ctx, st, run.ID)
	if err != nil || finished.State != jobStateFinished || finished.Processed != 10 ||
		finished.Failed != 0 || finished.Checkpoint != "key-10" || finished.FinishedAt == nil {
		t.Fatalf("finished run = %+v, %v", finished, err)
	}
	if !finished.Cutoff.Equal(run.Cutoff) {
		t.Fatalf("cutoff changed from %v to %v", run.Cutoff, finished.Cutoff)
	}
	if got := jobEffectCount(ctx, t, st); got != 10 {
		t.Fatalf("effects after resume = %d, want 10", got)
	}
	return finished
}

func assertResumedRunLeaseAndRestart(ctx context.Context, t *testing.T, st *Store,
	worker *JobWorker, run, finished JobRun, now time.Time,
) {
	t.Helper()
	var progress int
	var completed bool
	err := st.QueryRow(ctx, `SELECT progress, completed_at IS NOT NULL FROM core.job_run
		WHERE job = $1 AND scope = $2 AND due_window = $3`,
		jobLeaseJob, strconv.FormatInt(run.ID, 10), run.Cutoff).Scan(&progress, &completed)
	if err != nil || progress != 10 || !completed {
		t.Fatalf("shared lease progress=%d completed=%t err=%v", progress, completed, err)
	}
	if err := worker.Run(ctx, testJobKind, run.ID, jobExampleItem); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("finished run restarted: %v", err)
	}
	if err := worker.Run(ctx, "other", run.ID, jobExampleItem); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("wrong kind run = %v", err)
	}
	if !finished.Cutoff.Equal(run.Cutoff) {
		t.Fatalf("finished cutoff changed from %v to %v", run.Cutoff, finished.Cutoff)
	}
	startJobRun(ctx, t, worker, now.Add(time.Hour))
}

func TestPaymentsJobOneActiveRunPerKindAndLease(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, _ := jobTestStore(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	workers := []*JobWorker{newJobWorker(t, st, now), newJobWorker(t, st, now)}
	type startResult struct {
		run JobRun
		err error
	}
	results := make(chan startResult, len(workers))
	for _, worker := range workers {
		go func(worker *JobWorker) {
			run, err := worker.Start(ctx, testJobKind, now)
			results <- startResult{run: run, err: err}
		}(worker)
	}
	var run JobRun
	successes, conflicts := 0, 0
	for range workers {
		result := <-results
		if result.err == nil {
			run = result.run
			successes++
			continue
		}
		requireJobRunning(t, result.err)
		conflicts++
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("concurrent starts successes=%d conflicts=%d", successes, conflicts)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	item := func(ctx context.Context, _ pgx.Tx, _ JobRun) (string, error) {
		once.Do(func() { close(entered) })
		select {
		case <-release:
			return "", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	errs := make(chan error, 1)
	go func() {
		errs <- workers[0].Run(ctx, testJobKind, run.ID, item)
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first worker did not enter item")
	}
	otherCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	requireJobRunning(t, workers[1].Run(otherCtx, testJobKind, run.ID, item))
	close(release)
	if err := <-errs; err != nil {
		t.Fatalf("first worker: %v", err)
	}
	finished, err := loadJobRun(ctx, st, run.ID)
	if err != nil || finished.State != jobStateFinished {
		t.Fatalf("finished run = %+v, %v", finished, err)
	}
}

func TestPaymentsJobExpiredLeaseTakeoverFencesDisplacedWorker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, _ := jobTestStore(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	first := newJobWorker(t, st, now)
	later := newJobWorker(t, st, now.Add(2*time.Minute))
	run := startJobRun(ctx, t, first, now)
	var replacement JobRun
	err := first.Run(ctx, testJobKind, run.ID, func(ctx context.Context, _ pgx.Tx, _ JobRun) (string, error) {
		if _, err := first.Start(ctx, testJobKind, now); err == nil {
			t.Fatal("second run started while lease was live")
		} else {
			requireJobRunning(t, err)
		}
		var startErr error
		replacement, startErr = later.Start(ctx, testJobKind, now.Add(2*time.Minute))
		if startErr != nil {
			return "", startErr
		}
		return "displaced", nil
	})
	if !errors.Is(err, jobs.ErrLost) {
		t.Fatalf("displaced worker error = %v", err)
	}
	stopped, err := loadJobRun(ctx, st, run.ID)
	if err != nil || stopped.State != jobStateStopped || stopped.Processed != 0 {
		t.Fatalf("expired run = %+v, %v", stopped, err)
	}
	if err := later.Run(ctx, testJobKind, replacement.ID, func(context.Context, pgx.Tx, JobRun) (string, error) {
		return "", nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPaymentsJobFailureAndNonAdvancingCheckpoint(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, _ := jobTestStore(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	worker := newJobWorker(t, st, now)
	run := startJobRun(ctx, t, worker, now)
	failure := errors.New("failed item")
	err := worker.Run(ctx, testJobKind, run.ID, func(context.Context, pgx.Tx, JobRun) (string, error) {
		return "", failure
	})
	if !errors.Is(err, failure) {
		t.Fatalf("failed item error = %v", err)
	}
	failed, err := loadJobRun(ctx, st, run.ID)
	if err != nil || failed.State != jobStateStopped || failed.Failed != 1 ||
		failed.Processed != 0 || failed.Checkpoint != "" {
		t.Fatalf("failed run = %+v, %v", failed, err)
	}
	stalled := startJobRun(ctx, t, worker, now)
	err = worker.Run(ctx, testJobKind, stalled.ID, func(context.Context, pgx.Tx, JobRun) (string, error) {
		return "same", nil
	})
	if err == nil {
		t.Fatal("non-advancing checkpoint accepted")
	}
	stalledRun, err := loadJobRun(ctx, st, stalled.ID)
	if err != nil || stalledRun.State != jobStateStopped || stalledRun.Failed != 1 ||
		stalledRun.Processed != 1 || stalledRun.Checkpoint != "same" {
		t.Fatalf("stalled run = %+v, %v", stalledRun, err)
	}
}

func TestPaymentsJobStoreRejectsStaleStateChanges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, _ := jobTestStore(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	worker := newJobWorker(t, st, now)
	run := startJobRun(ctx, t, worker, now)
	err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		invalid := run
		if err := changeJobState(ctx, tx, &invalid, jobStateFinished, now); !errors.Is(err, domain.ErrConflict) {
			return fmt.Errorf("invalid transition = %w", err)
		}
		unstarted := run
		if err := advanceCheckpoint(ctx, tx, &unstarted, "key-1"); !errors.Is(err, domain.ErrConflict) {
			return fmt.Errorf("unstarted checkpoint = %w", err)
		}
		stale := JobRun{ID: run.ID, State: jobStateClaimed, Revision: run.Revision + 10}
		if err := changeJobState(ctx, tx, &stale, jobStateRunning, now); !errors.Is(err, domain.ErrConflict) {
			return fmt.Errorf("stale revision = %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Run(ctx, testJobKind, run.ID+1000, jobExampleItem); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing run = %v", err)
	}
}

func TestPaymentsJobServiceRunsRegisteredTriggers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, _ := jobTestStore(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if _, err := NewJobService(ctx, nil, clock.NewFixedClock(now)); err == nil {
		t.Fatal("JobService accepted a missing store")
	}
	service, err := NewJobService(ctx, st, clock.NewFixedClock(now))
	if err != nil {
		t.Fatal(err)
	}
	if err := service.RunHourly(ctx, JobSurgeWatch, now); err != nil {
		t.Fatal(err)
	}
	if err := service.RunHourly(ctx, JobSurgeWatch, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := service.RunHourly(ctx, JobRefundHoldResolution, now); err != nil {
		t.Fatal(err)
	}
	if err := service.RunEvent(ctx, BankStatementLoadedEventType, now.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	for kind, want := range map[string]int{JobSurgeWatch: 2, JobRefundHoldResolution: 1, JobBankLineMatching: 1} {
		var count int
		err := st.QueryRow(ctx, `SELECT count(*) FROM payments.job_run
			WHERE kind=$1 AND state=$2 AND processed=0 AND checkpoint=''`,
			kind, jobStateFinished).Scan(&count)
		if err != nil || count != want {
			t.Fatalf("%s finished runs = %d, %v; want %d", kind, count, err, want)
		}
	}
	active := newJobWorker(t, st, now)
	if _, err := active.Start(ctx, JobSurgeWatch, now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	requireJobRunning(t, service.RunHourly(ctx, JobSurgeWatch, now.Add(2*time.Hour)))
}
