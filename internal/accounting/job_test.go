package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const testKind = "example"

func jobFixture(t *testing.T) (*Store, *JobWorker, JobRun) {
	t.Helper()
	ctx := t.Context()
	url := storetest.AccountingURL(t)
	db, err := OpenStore(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := db.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	_, err = admin.Exec(ctx, `CREATE TABLE accounting.effect (item int PRIMARY KEY);
		GRANT INSERT, SELECT ON accounting.effect TO civiclevy_accounting_runtime`)
	if closeErr := admin.Close(ctx); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	worker := jobWorker(t, db, time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	run := startTestJob(t, worker, testKind)
	return db, worker, run
}

func jobWorker(t *testing.T, db *Store, at time.Time) *JobWorker {
	t.Helper()
	worker, err := NewJobWorker(t.Context(), db, clock.NewFixedClock(at))
	if err != nil {
		t.Fatal(err)
	}
	return worker
}

func startTestJob(t *testing.T, worker *JobWorker, kind string) JobRun {
	t.Helper()
	run, err := worker.Start(t.Context(), kind, "2026-12-14", "EXAMPLE-1")
	if err != nil {
		t.Fatal(err)
	}
	return run
}

// The key is deliberately different from the count. Replaying an effect
// fails on the primary key, skipping one leaves a gap.
func exampleItem(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	n := 0
	if run.Checkpoint != "" {
		if _, err := fmt.Sscanf(run.Checkpoint, "key-%d", &n); err != nil {
			return "", err
		}
	}
	if n == 10 {
		return "", nil
	}
	_, err := tx.Exec(ctx, "INSERT INTO effect VALUES ($1)", n+1)
	return fmt.Sprintf("key-%d", n+1), err
}

func assertFinished(t *testing.T, db *Store, initial JobRun) {
	t.Helper()
	run, err := loadJob(t.Context(), db, initial.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.State != "finished" || run.Processed != 10 || run.Checkpoint != "key-10" || run.FinishedAt == nil {
		t.Fatalf("final run = %+v", run)
	}
	if !run.Cutoff.Equal(initial.Cutoff) || run.AsOf != initial.AsOf || run.PackVersion != initial.PackVersion {
		t.Fatalf("inputs changed from %+v to %+v", initial, run)
	}
	var count, progress int
	err = db.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM effect WHERE item BETWEEN 1 AND 10), progress
		FROM core.job_run WHERE scope=$1 AND completed_at IS NOT NULL`, strconv.FormatInt(run.ID, 10)).Scan(&count, &progress)
	if err != nil || count != 10 || progress != 10 {
		t.Fatalf("effects=%d progress=%d err=%v", count, progress, err)
	}
}

func requireRunningConflict(t *testing.T, err error) {
	t.Helper()
	fields, ok := api.ConflictFields(err)
	if !ok || api.Status(err) != http.StatusConflict || fields[0].Reason != "job_running" {
		t.Fatalf("expected 409 job_running, got %v (%v)", err, fields)
	}
}

func TestJobStopsAtFourAndResumesOnce(t *testing.T) {
	t.Parallel()
	db, worker, run := jobFixture(t)
	ctx := t.Context()
	if run.State != "claimed" {
		t.Fatalf("start = %+v", run)
	}
	_, err := worker.Start(ctx, run.Kind, run.AsOf, run.PackVersion)
	requireRunningConflict(t, err)
	err = worker.Run(ctx, run.Kind, run.ID, func(ctx context.Context, tx pgx.Tx, current JobRun) (string, error) {
		if current.Processed == 4 {
			_, err := worker.Start(ctx, run.Kind, "2026-12-15", run.PackVersion)
			requireRunningConflict(t, err)
			return "", ErrStopJob
		}
		return exampleItem(ctx, tx, current)
	})
	if !errors.Is(err, ErrStopJob) {
		t.Fatal(err)
	}
	stopped, err := loadJob(ctx, db, run.ID)
	if err != nil || stopped.State != "stopped" || stopped.Processed != 4 || stopped.Failed != 0 || stopped.FinishedAt != nil {
		t.Fatalf("stop = %+v, %v", stopped, err)
	}
	if err := worker.Run(ctx, run.Kind, run.ID, exampleItem); err != nil {
		t.Fatal(err)
	}
	assertFinished(t, db, run)
	if err := worker.Run(ctx, run.Kind, run.ID, exampleItem); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("finished run restarted: %v", err)
	}
	startTestJob(t, worker, run.Kind)
}

func TestJobLeaseTakeoverFencesDisplacedItem(t *testing.T) {
	t.Parallel()
	db, worker, run := jobFixture(t)
	ctx := t.Context()
	other := jobWorker(t, db, run.Cutoff.Add(2*time.Minute))
	err := worker.Run(ctx, run.Kind, run.ID, func(ctx context.Context, tx pgx.Tx, current JobRun) (string, error) {
		if current.Processed == 4 {
			requireRunningConflict(t, worker.Run(ctx, run.Kind, run.ID, exampleItem))
			if err := other.Run(ctx, run.Kind, run.ID, exampleItem); err != nil {
				return "", err
			}
			_, err := tx.Exec(ctx, "INSERT INTO effect VALUES (11)")
			return "displaced", err
		}
		return exampleItem(ctx, tx, current)
	})
	if !errors.Is(err, jobs.ErrLost) {
		t.Fatalf("displaced worker = %v", err)
	}
	assertFinished(t, db, run)
	var extra bool
	if err := db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM effect WHERE item=11)").Scan(&extra); err != nil || extra {
		t.Fatalf("displaced effect: %v %v", extra, err)
	}
}

func TestJobFailureRollsBackBeforeRetry(t *testing.T) {
	t.Parallel()
	db, worker, run := jobFixture(t)
	ctx := t.Context()
	failure := errors.New("failed item")
	err := worker.Run(ctx, run.Kind, run.ID, func(ctx context.Context, tx pgx.Tx, r JobRun) (string, error) {
		if _, err := exampleItem(ctx, tx, r); err != nil {
			return "", err
		}
		return "", failure
	})
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	stopped, err := loadJob(ctx, db, run.ID)
	if err != nil || stopped.Failed != 1 || stopped.Processed != 0 || stopped.Checkpoint != "" {
		t.Fatalf("failed run=%+v, %v", stopped, err)
	}
	newRun := startTestJob(t, worker, run.Kind)
	requireRunningConflict(t, worker.Run(ctx, run.Kind, run.ID, exampleItem))
	if err := worker.Run(ctx, newRun.Kind, newRun.ID, exampleItem); err != nil {
		t.Fatal(err)
	}
	assertFinished(t, db, newRun)
}

func TestExpiredJobReleasesKindForNewStart(t *testing.T) {
	t.Parallel()
	db, worker, run := jobFixture(t)
	ctx := t.Context()
	other := jobWorker(t, db, run.Cutoff.Add(2*time.Minute))
	err := worker.Run(ctx, run.Kind, run.ID, func(ctx context.Context, _ pgx.Tx, _ JobRun) (string, error) {
		h := NewJobHandler(db, other.clock)
		body := jobResponse(ctx, t, h, http.MethodGet, "/"+strconv.FormatInt(run.ID, 10), officer, http.StatusOK)
		var got JobRun
		if err := json.Unmarshal([]byte(body), &got); err != nil || got.State != stopped {
			t.Fatalf("expired status = %s, %v", body, err)
		}
		_, err := other.Start(ctx, run.Kind, run.AsOf, run.PackVersion)
		if err != nil {
			t.Fatalf("new start after expiry: %v", err)
		}
		return "stale", nil
	})
	if !errors.Is(err, jobs.ErrLost) {
		t.Fatalf("old worker = %v", err)
	}
}

func TestJobTransitionGuards(t *testing.T) {
	t.Parallel()
	for _, pair := range [][2]string{{claimed, finished}, {stopped, finished}, {finished, running}, {running, running}} {
		r := JobRun{State: pair[0]}
		if _, err := r.transition(pair[1]); !errors.Is(err, domain.ErrConflict) {
			t.Errorf("%s to %s = %v", pair[0], pair[1], err)
		}
	}
}
