package clearance

import (
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/jobs"
)

func TestE1jStartupAndTimerShareOneScheduledWindow(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, _ := newTestService(t, c)
	_, err := svc.commitCase(t.Context(), refundCase("race", "race"))
	requireNoError(t, "commit", err)
	c.Advance(48 * time.Hour)
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, id := range []string{"startup-catch-up", "daily-run-2026-12-17"} {
		go func() {
			<-start
			_, err := svc.RunScheduledDaily(t.Context(), id)
			results <- err
		}()
	}
	close(start)
	for range 2 {
		requireNoError(t, "scheduled run", <-results)
	}
	c.Advance(time.Minute)
	_, err = svc.RunScheduledDaily(t.Context(), "restart")
	requireNoError(t, "restart", err)
	requireEqual(t, "completed once", scalarCount(t, st, `SELECT count(*) FROM job_run
 WHERE job = 'task_notice_escalation' AND scope = 'registry' AND due_window = '2026-12-17 01:00:00+00'
 AND token = 1 AND completed_at IS NOT NULL AND progress = 1`), int64(1))
	requireEqual(t, "one event", len(escalationEvents(t, st)), 1)
}

func TestE1jExpiredOwnerCannotCommitNoticeOrProgress(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, _ := newTestService(t, c)
	item, err := svc.commitCase(t.Context(), refundCase("expired", "expired"))
	requireNoError(t, "commit", err)
	c.Advance(48 * time.Hour)
	ctx := t.Context()
	key := escalationKey(c.Now())
	old, err := jobs.Claim(ctx, st, c, key, c.Now())
	requireNoError(t, "claim", err)
	c.Advance(time.Hour)
	current, err := jobs.Claim(ctx, st, c, key, c.Now())
	requireNoError(t, "reclaim", err)
	requireTrue(t, "cutoff retained", current.Cutoff().Equal(old.Cutoff()))
	id := item.Tasks[0].ID
	ok, err := svc.escalateNotice(ctx, id, old, "old")
	requireTrue(t, "fenced", !ok && errors.Is(err, jobs.ErrLost))
	requireTrue(t, "completion fenced", errors.Is(old.Complete(ctx), jobs.ErrLost))
	requireEqual(t, "no progress", scalarCount(t, st, "SELECT progress FROM job_run"), int64(0))
	requireEqual(t, "no events", len(escalationEvents(t, st)), 0)
	notice, err := svc.GetNotice(ctx, id)
	requireNoError(t, "read", err)
	requireEqual(t, "pending", notice.EscalationState, EscalationPending)
	ok, err = svc.escalateNotice(ctx, id, current, "new")
	requireNoError(t, "new owner", err)
	requireTrue(t, "escalated", ok)
	requireEqual(t, "progress", scalarCount(t, st, "SELECT progress FROM job_run"), int64(1))
}
