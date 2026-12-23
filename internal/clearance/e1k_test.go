package clearance

import (
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/jobs"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func threeDue(t *testing.T, svc *Service, c *stepClock) []TaskNotice {
	t.Helper()
	var notices []TaskNotice
	for _, ref := range []string{"first", "second", "third"} {
		item, err := svc.commitCase(t.Context(), refundCase(ref, ref))
		requireNoError(t, "commit", err)
		notices = append(notices, item.Tasks[0])
	}
	c.Advance(48 * time.Hour)
	return notices
}

func TestE1kRestartAfterFirstCommitEscalatesEachNoticeOnce(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, pack := newTestService(t, c)
	notices := threeDue(t, svc, c)
	ctx := t.Context()
	lease, err := jobs.Claim(ctx, st, c, escalationKey(c.Now().Add(-11*time.Hour)), c.Now())
	requireNoError(t, "claim", err)
	ok, err := svc.escalateNotice(ctx, notices[0].ID, lease, "first")
	requireNoError(t, "first commit", err)
	requireTrue(t, "first escalated", ok)
	c.Advance(time.Hour)
	resumed := NewService(st, pack, c)
	result, err := resumed.RunScheduledDaily(ctx, "restart")
	requireNoError(t, "resume", err)
	requireEqual(t, "resumed", result.Escalated, 2)
	requireEqual(t, "progress", scalarCount(t, st, "SELECT progress FROM job_run"), int64(3))
	counts := map[string]int{}
	for _, event := range escalationEvents(t, st) {
		counts[event.ID]++
	}
	for _, notice := range notices {
		requireEqual(t, "event count", counts[outbox.TaskEscalationEventID(notice.IdempotencyKey)], 1)
	}
}

func TestE1kExhaustedSecondNoticeLeavesOneUnresolvedAndCompletesThird(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, _ := newTestService(t, c)
	notices := threeDue(t, svc, c)
	_, err := st.Exec(t.Context(), `CREATE SEQUENCE failed_marks;
 CREATE FUNCTION fail_second() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
 PERFORM nextval('failed_marks');
 RAISE EXCEPTION 'failed mark';
 END $$;
 CREATE TRIGGER fail_second BEFORE UPDATE ON task_notice FOR EACH ROW
 WHEN (NEW.case_ref='second') EXECUTE FUNCTION fail_second()`)
	requireNoError(t, "install trigger", err)
	result, err := svc.RunScheduledDaily(t.Context(), "scheduled")
	requireNoError(t, "partial run", err)
	requireEqual(t, "completed", result.Escalated, 2)
	requireEqual(t, "unresolved", result.Unresolved, 1)
	requireEqual(t, "attempts", scalarCount(t, st, "SELECT last_value FROM failed_marks"), int64(3))
	third, err := svc.GetNotice(t.Context(), notices[2].ID)
	requireNoError(t, "third", err)
	assertEscalatedNotice(t, third, c.Now())
	requireEqual(t, "events", len(escalationEvents(t, st)), 2)
}

func TestE1kReclaimSkipsExhaustedPageAndRetainsCutoff(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, pack := newTestService(t, c)
	ctx := t.Context()
	notices := threeDue(t, svc, c)
	cutoff := c.Now()
	key := escalationKey(cutoff.Add(-11 * time.Hour))
	lease, err := jobs.Claim(ctx, st, c, key, cutoff)
	requireNoError(t, "claim", err)
	_, err = st.Exec(ctx, `UPDATE task_notice SET deadline=deadline+interval '1 hour' WHERE id=$1`, notices[2].ID)
	requireNoError(t, "later deadline", err)
	_, err = st.Exec(ctx, `INSERT INTO task_notice(case_ref,destination,action,idempotency_key,deadline,
 acknowledgement_state,escalation_state,created_at,updated_at)
 SELECT case_ref,destination,action,'failed-'||i,deadline-interval '1 minute',
 acknowledgement_state,escalation_state,created_at,updated_at
 FROM task_notice CROSS JOIN generate_series(1,$1::int) i WHERE id=$2`, escalationBatchSize, notices[0].ID)
	requireNoError(t, "insert page", err)
	_, err = st.Exec(ctx, `INSERT INTO job_item_failure SELECT $1,$2,$3,id,$4 FROM task_notice
 WHERE deadline<$5`, key.Job, key.Scope, key.Window, maxAttempts, cutoff)
	requireNoError(t, "exhaust first page", err)
	c.Advance(time.Hour)
	workers, err := st.WorkerPool(ctx, EscalationWorkers+1)
	requireNoError(t, "worker pool", err)
	result, err := NewService(workers, pack, c).RunScheduledDaily(ctx, "reclaim")
	requireNoError(t, "resume", err)
	requireEqual(t, "exhausted", result.Unresolved, escalationBatchSize)
	requireEqual(t, "next page", result.Escalated, 2)
	requireEqual(t, "fixed cutoff", result.Due, escalationBatchSize+2)
	requireTrue(t, "old owner cannot record failures", errors.Is(lease.RecordFailure(ctx, notices[0].ID), jobs.ErrLost))
}

func TestE1kLeaseLossAbortsPageWithoutSpendingRetries(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, _ := newTestService(t, c)
	threeDue(t, svc, c)
	ctx := t.Context()
	lease, err := jobs.Claim(ctx, st, c, escalationKey(c.Now()), c.Now())
	requireNoError(t, "claim", err)
	c.Advance(time.Hour)
	run := escalationRun{svc: svc, lease: lease, requestID: "expired", scheduled: true}
	var result EscalationResult
	err = run.process(ctx, &result)
	requireTrue(t, "lost lease", errors.Is(err, jobs.ErrLost))
	requireEqual(t, "attempts", scalarCount(t, st, "SELECT count(*) FROM job_item_failure"), int64(0))
	requireEqual(t, "events", len(escalationEvents(t, st)), 0)
}
