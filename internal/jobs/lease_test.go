package jobs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestHeartbeatProtectsCommittedClaimAndStopsOnDisplacement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.New(t)
	now := time.Date(2026, 12, 17, 1, 0, 0, 0, time.UTC)
	key := Key{"job", "scope", now}
	claim := func(at time.Time) *Lease {
		t.Helper()
		l, err := Claim(ctx, st, clock.NewFixedClock(at), key, at)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	l := claim(now)
	if claim(now) != nil {
		t.Fatal("second worker started")
	}
	l.clock = clock.NewFixedClock(now.Add(leaseDuration / 2))
	err := l.run(ctx, 10*time.Millisecond, func(work context.Context) error {
		timeout, cancel := context.WithTimeout(work, 5*time.Second)
		defer cancel()
		for {
			var renewed bool
			if err := st.QueryRow(timeout, "SELECT expires_at > $1 FROM job_run", now.Add(leaseDuration)).Scan(&renewed); err != nil {
				return err
			}
			if renewed {
				break
			}
			time.Sleep(time.Millisecond)
		}
		if claim(now.Add(leaseDuration)) != nil {
			t.Fatal("premature takeover")
		}
		if claim(now.Add(2*leaseDuration)) == nil {
			t.Fatal("expired lease unavailable")
		}
		<-timeout.Done()
		return context.Cause(timeout)
	})
	if !errors.Is(err, ErrLost) {
		t.Fatalf("heartbeat failure = %v", err)
	}
}

func TestWindowRetryAndCompletion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.New(t)
	now := time.Date(2026, 12, 17, 1, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(now)
	key := Key{"job", "scope", now}
	claim := func(k Key) *Lease {
		t.Helper()
		l, err := Claim(ctx, st, c, k, now)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	failed := errors.New("item failed")
	if err := claim(key).Run(ctx, func(context.Context) error { return failed }); !errors.Is(err, failed) {
		t.Fatalf("failure = %v", err)
	}
	retry := claim(key)
	if !retry.Cutoff().Equal(now) {
		t.Fatal("incorrect cutoff")
	}
	if err := retry.Run(ctx, func(ctx context.Context) error {
		return st.WithTx(ctx, retry.Advance)
	}); err != nil {
		t.Fatal(err)
	}
	if claim(key) != nil {
		t.Fatal("completed window claimed again")
	}
	for _, other := range []Key{{"other", "scope", now}, {"job", "other", now}, {"job", "scope", now.AddDate(0, 0, 1)}} {
		if claim(other) == nil {
			t.Fatalf("independent key blocked: %v", other)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := Claim(canceled, st, c, key, now); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel = %v", err)
	}
	if _, err := Claim(ctx, st, c, Key{}, now); err == nil {
		t.Fatal("empty key accepted")
	}
}

func TestFailureCountSurvivesReclaimWithoutAdvancingProgress(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.New(t)
	now := time.Date(2026, 12, 17, 1, 0, 0, 0, time.UTC)
	key := Key{"escalate", "office", now}
	claim := func(at time.Time) *Lease {
		t.Helper()
		l, err := Claim(ctx, st, clock.NewFixedClock(at), key, at)
		if err != nil || l == nil {
			t.Fatalf("claim = %v, %v", l, err)
		}
		if l.Key() != key {
			t.Fatalf("window = %v", l.Key())
		}
		return l
	}
	old := claim(now)
	if err := old.RecordFailure(ctx, 7); err != nil {
		t.Fatal(err)
	}
	if err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		ok, err := FenceExpired(ctx, tx, key, now.Add(leaseDuration))
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("expired generation still live")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.WithTx(ctx, old.Guard); !errors.Is(err, ErrLost) {
		t.Fatalf("expired guard = %v", err)
	}
	current := claim(now.Add(leaseDuration))
	if err := old.RecordFailure(ctx, 7); !errors.Is(err, ErrLost) {
		t.Fatalf("stale failure = %v", err)
	}
	if err := current.RecordFailure(ctx, 7); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := current.RecordFailure(canceled, 7); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled failure = %v", err)
	}
	var attempts, progress int
	err := st.QueryRow(ctx, `SELECT attempts, progress FROM job_item_failure
 JOIN job_run USING (job,scope,due_window) WHERE item_id=7`).Scan(&attempts, &progress)
	if err != nil || attempts != 2 || progress != 0 {
		t.Fatalf("attempts=%d progress=%d err=%v", attempts, progress, err)
	}
}

func TestCatchUpDistinguishesRunningAndComplete(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(now)
	key := Key{"stage", "all", now}
	ctx := WithCatchUp(t.Context())
	active, err := Claim(ctx, st, c, key, now)
	if err != nil || active == nil {
		t.Fatalf("initial claim: %v, %v", active, err)
	}
	wait, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if _, err := Claim(wait, st, c, key, now); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("live window skipped: %v", err)
	}
	if err := active.Complete(ctx); err != nil {
		t.Fatal(err)
	}
	if lease, err := Claim(ctx, st, c, key, now); err != nil || lease != nil {
		t.Fatalf("completed stage claimed: %v, %v", lease, err)
	}
}

func TestFenceClaimRespectsLateLease(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	start := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	key := Key{"payments", "23", start}
	c := clock.NewFixedClock(start.Add(leaseDuration / 2))
	ctx := t.Context()
	fence := func(at time.Time, want bool) {
		t.Helper()
		err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			got, err := FenceClaim(ctx, tx, key, start, at)
			if got != want {
				t.Errorf("fenced at %v = %v, want %v", at, got, want)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	fence(c.Now(), false)
	active, err := Claim(ctx, st, c, key, start)
	if err != nil || active == nil {
		t.Fatalf("late lease: %v, %v", active, err)
	}
	fence(start.Add(leaseDuration), false)
	fence(c.Now().Add(leaseDuration), true)
	if err := st.WithTx(ctx, active.Guard); !errors.Is(err, ErrLost) {
		t.Fatalf("displaced worker guard: %v", err)
	}
}
