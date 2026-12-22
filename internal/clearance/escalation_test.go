package clearance

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/jobs"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestE1cCase2DailyJobEscalatesOnlyUnacknowledgedTaskOnceAtDeadline(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	logger, logs := captureLogger()
	svc, st, _ := newTestService(t, c, WithLogger(logger))
	acked, err := svc.CommitCase(t.Context(), refundCase("case-escalate-acked", "retry-acked"))
	requireNoError(t, "CommitCase acked", err)
	open, err := svc.CommitCase(t.Context(), refundCase("case-escalate-open", "retry-open"))
	requireNoError(t, "CommitCase open", err)
	c.Advance(time.Hour)
	_, err = svc.AcknowledgeNotice(t.Context(), acked.Tasks[0].ID)
	requireNoError(t, "AcknowledgeNotice", err)
	deadline := testInstant.Add(48 * time.Hour)
	c.Advance(48*time.Hour - time.Hour)
	requireTrue(t, "clock at deadline", c.Now().Equal(deadline))
	first, err := svc.RunDaily(t.Context(), "daily-run-1")
	requireNoError(t, "first RunDaily", err)
	requireEqual(t, "first escalated", first.Escalated, 1)
	requireEqual(t, "first due", first.Due, 1)
	second, err := svc.RunDaily(t.Context(), "daily-run-2")
	requireNoError(t, "second RunDaily", err)
	requireEqual(t, "second escalated", second.Escalated, 0)
	requireEqual(t, "second due", second.Due, 0)
	c.Advance(24 * time.Hour)
	third, err := svc.RunDaily(t.Context(), "daily-run-3")
	requireNoError(t, "third RunDaily", err)
	requireEqual(t, "third escalated", third.Escalated, 0)

	counts := scalarCount(t, st,
		`SELECT count(*) FROM task_notice WHERE acknowledgement_state = 'pending' AND escalation_state = 'escalated'`)
	requireEqual(t, "escalated unacknowledged rows", counts, int64(1))
	got := scalarCount(t, st,
		`SELECT count(*) FROM task_notice WHERE id = $1 AND acknowledgement_state = 'acknowledged' AND escalation_state = 'pending'`,
		acked.Tasks[0].ID)
	requireEqual(t, "acknowledged notice state", got, int64(1))
	escalated, err := svc.GetNotice(t.Context(), open.Tasks[0].ID)
	requireNoError(t, "GetNotice open", err)
	assertEscalatedNotice(t, escalated, deadline)
	assertEscalationEvent(t, st, escalated, deadline)
	assertEscalationLogs(t, logs.String())
}

func assertEscalatedNotice(t *testing.T, escalated TaskNotice, deadline time.Time) {
	t.Helper()
	requireEqual(t, "escalation state", escalated.EscalationState, EscalationEscalated)
	requireTrue(t, "escalated at set", escalated.EscalatedAt != nil)
	requireTrue(t, "escalated at deadline", escalated.EscalatedAt != nil && escalated.EscalatedAt.Equal(deadline))
	requireTrue(t, "escalation event id set", escalated.EscalationEventID != "")
	_ = t
}

func assertEscalationEvent(t *testing.T, st *store.Store, escalated TaskNotice, deadline time.Time) {
	t.Helper()
	events := escalationEvents(t, st)
	requireEqual(t, "escalation outbox rows", len(events), 1)
	event := events[0]
	requireEqual(t, "event id", event.ID, outbox.TaskEscalationEventID(escalated.IdempotencyKey))
	requireEqual(t, "event id matches notice", event.ID, escalated.EscalationEventID)
	requireEqual(t, "event type", event.Type, outbox.EventType(outbox.ActionTaskEscalated))
	requireEqual(t, "event subject", event.Subject, "task-notice:"+escalated.IdempotencyKey)
	requireEqual(t, "event idempotency", event.Data.IdempotencyKey, escalated.IdempotencyKey)
	requireEqual(t, "event case", event.Data.CaseReference, escalated.CaseRef)
	requireEqual(t, "event destination", event.Data.Destination, DestinationAccounting)
	requireEqual(t, "event action", event.Data.TaskAction, ActionRefund)
	requireTrue(t, "event time", event.Time.Equal(deadline))
	requireEqual(t, "event sequence", event.Sequence, 1)
	requireEqual(t, "event notice id", event.Data.TaskNoticeID, escalated.ID)
	requireTrue(t, "event deadline set", event.Data.TaskDeadline != nil)
	requireTrue(t, "event deadline", event.Data.TaskDeadline != nil && event.Data.TaskDeadline.Equal(deadline))
}

func assertEscalationLogs(t *testing.T, logs string) {
	t.Helper()
	requireTrue(t, "escalation logs missing", strings.Contains(logs, "task notice escalated"))
	requireTrue(t, "completion logs missing", strings.Contains(logs, "task notice escalation run completed"))
	requireTrue(t, "escalated count log missing", strings.Contains(logs, "escalated=1"))
}

func TestE1cRunBeforeDeadlineEscalatesNothing(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, _ := newTestService(t, c)
	committed, err := svc.CommitCase(t.Context(), refundCase("case-early", "retry-early"))
	if err != nil {
		t.Fatalf("CommitCase: %v", err)
	}
	c.Advance(48*time.Hour - time.Second)
	result, err := svc.RunDaily(t.Context(), "daily-early")
	if err != nil {
		t.Fatalf("RunDaily early: %v", err)
	}
	if result.Escalated != 0 || result.Due != 0 {
		t.Fatalf("early result = %+v, want no escalation", result)
	}
	if events := escalationEvents(t, st); len(events) != 0 {
		t.Fatalf("early outbox rows = %d, want 0", len(events))
	}
	notice, err := svc.GetNotice(t.Context(), committed.Tasks[0].ID)
	if err != nil {
		t.Fatalf("GetNotice: %v", err)
	}
	if notice.EscalationState != EscalationPending || notice.EscalatedAt != nil {
		t.Fatalf("early notice = %+v", notice)
	}
	c.Advance(time.Second)
	result, err = svc.RunDaily(t.Context(), "daily-exact")
	if err != nil {
		t.Fatalf("RunDaily exact deadline: %v", err)
	}
	if result.Escalated != 1 {
		t.Fatalf("deadline result = %+v, want 1 escalated", result)
	}
}

func TestE1cAcknowledgementBeforeDeadlineSuppressesEscalation(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, _ := newTestService(t, c)
	committed, err := svc.CommitCase(t.Context(), refundCase("case-ack-before", "retry-ack-before"))
	if err != nil {
		t.Fatalf("CommitCase: %v", err)
	}
	c.Advance(time.Hour)
	if _, err := svc.AcknowledgeNotice(t.Context(), committed.Tasks[0].ID); err != nil {
		t.Fatalf("AcknowledgeNotice: %v", err)
	}
	c.Advance(47 * time.Hour)
	result, err := svc.RunDaily(t.Context(), "daily-ack-before")
	if err != nil {
		t.Fatalf("RunDaily: %v", err)
	}
	if result.Escalated != 0 || result.Due != 0 {
		t.Fatalf("result = %+v, want suppressed escalation", result)
	}
	if events := escalationEvents(t, st); len(events) != 0 {
		t.Fatalf("outbox rows = %d, want 0", len(events))
	}
	notice, err := svc.GetNotice(t.Context(), committed.Tasks[0].ID)
	if err != nil {
		t.Fatalf("GetNotice: %v", err)
	}
	if notice.AcknowledgementState != AcknowledgementAcknowledged ||
		notice.EscalationState != EscalationPending || notice.EscalatedAt != nil {
		t.Fatalf("notice after suppression = %+v", notice)
	}
}

func TestE1cAcknowledgementAfterEscalationKeepsEscalation(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, _ := newTestService(t, c)
	committed, err := svc.CommitCase(t.Context(), refundCase("case-ack-after", "retry-ack-after"))
	if err != nil {
		t.Fatalf("CommitCase: %v", err)
	}
	deadline := testInstant.Add(48 * time.Hour)
	c.Advance(48 * time.Hour)
	if _, err := svc.RunDaily(t.Context(), "daily-before-ack"); err != nil {
		t.Fatalf("RunDaily: %v", err)
	}
	before, err := svc.GetNotice(t.Context(), committed.Tasks[0].ID)
	if err != nil {
		t.Fatalf("GetNotice escalated: %v", err)
	}
	c.Advance(time.Hour)
	ackAt := c.Now()
	acked, err := svc.AcknowledgeNotice(t.Context(), committed.Tasks[0].ID)
	if err != nil {
		t.Fatalf("AcknowledgeNotice after escalation: %v", err)
	}
	if acked.AcknowledgementState != AcknowledgementAcknowledged || acked.AcknowledgedAt == nil ||
		!acked.AcknowledgedAt.Equal(ackAt) {
		t.Fatalf("acknowledgement after escalation = %+v", acked)
	}
	if acked.EscalationState != EscalationEscalated || acked.EscalatedAt == nil ||
		before.EscalatedAt == nil || !acked.EscalatedAt.Equal(*before.EscalatedAt) ||
		acked.EscalationEventID != before.EscalationEventID ||
		!acked.EscalatedAt.Equal(deadline) {
		t.Fatalf("acknowledgement retracted escalation: before=%+v after=%+v", before, acked)
	}
	result, err := svc.RunDaily(t.Context(), "daily-after-ack")
	if err != nil {
		t.Fatalf("RunDaily after ack: %v", err)
	}
	if result.Escalated != 0 {
		t.Fatalf("result after ack = %+v, want 0", result)
	}
	if events := escalationEvents(t, st); len(events) != 1 {
		t.Fatalf("outbox rows = %d, want 1", len(events))
	}
}

func TestE1cEscalationOutboxSharesTransactionWithEscalatedMark(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, _ := newTestService(t, c)
	committed, err := svc.CommitCase(t.Context(), refundCase("case-tx", "retry-tx"))
	if err != nil {
		t.Fatalf("CommitCase: %v", err)
	}
	notice := committed.Tasks[0]
	installFailureTrigger(t, st, "task_notice", "fail_e1c_task_notice_update")
	c.Advance(48 * time.Hour)
	if _, err := svc.RunDaily(t.Context(), "daily-fail"); err == nil {
		t.Fatal("RunDaily with failing mark = nil, want error")
	}
	if got := scalarCount(t, st, `SELECT count(*) FROM task_notice WHERE id = $1 AND escalation_state = 'pending'`, notice.ID); got != 1 {
		t.Fatalf("notice pending after failed mark = %d, want 1", got)
	}
	if events := escalationEvents(t, st); len(events) != 0 {
		t.Fatalf("outbox rows after rolled-back mark = %d, want 0", len(events))
	}
	dropFailureTrigger(t, st, "task_notice", "fail_e1c_task_notice_update", "fail_e1c_task_notice_update")
	result, err := svc.RunDaily(t.Context(), "daily-recover")
	if err != nil {
		t.Fatalf("RunDaily after trigger drop: %v", err)
	}
	if result.Escalated != 1 {
		t.Fatalf("recovered result = %+v, want 1 escalated", result)
	}
	events := escalationEvents(t, st)
	if len(events) != 1 {
		t.Fatalf("outbox rows after recovery = %d, want 1", len(events))
	}
	if events[0].ID != outbox.TaskEscalationEventID(notice.IdempotencyKey) {
		t.Fatalf("stable escalation event id = %q", events[0].ID)
	}
}

func TestE1cCommittedEscalationEventBeforeMarkNeverDuplicates(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, _ := newTestService(t, c)
	committed, err := svc.CommitCase(t.Context(), refundCase("case-crash", "retry-crash"))
	if err != nil {
		t.Fatalf("CommitCase: %v", err)
	}
	notice := committed.Tasks[0]
	deadline := testInstant.Add(48 * time.Hour)
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, appendErr := outbox.AppendTaskEscalation(ctx, tx, outbox.TaskEscalation{
			NoticeID: notice.ID, CaseReference: notice.CaseRef,
			IdempotencyKey: notice.IdempotencyKey, Destination: notice.Destination,
			TaskAction: notice.Action, Deadline: notice.Deadline,
			RequestID: "crashed-before-mark", Time: deadline,
		})
		return appendErr
	})
	if err != nil {
		t.Fatalf("simulated committed outbox event: %v", err)
	}
	if events := escalationEvents(t, st); len(events) != 1 {
		t.Fatalf("simulated outbox rows = %d, want 1", len(events))
	}
	c.Advance(48 * time.Hour)
	result, err := svc.RunDaily(t.Context(), "daily-after-crash")
	if err != nil {
		t.Fatalf("RunDaily: %v", err)
	}
	if result.Escalated != 1 {
		t.Fatalf("result = %+v, want 1 escalated", result)
	}
	if events := escalationEvents(t, st); len(events) != 1 {
		t.Fatalf("outbox rows after crash recovery = %d, want 1", len(events))
	}
	escalated, err := svc.GetNotice(t.Context(), notice.ID)
	if err != nil {
		t.Fatalf("GetNotice: %v", err)
	}
	if escalated.EscalationState != EscalationEscalated ||
		escalated.EscalationEventID != outbox.TaskEscalationEventID(notice.IdempotencyKey) {
		t.Fatalf("notice after crash recovery = %+v", escalated)
	}
}

func TestE1cEscalationHelpersSkipAlreadyHandledNoticesAndReportErrors(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, _ := newTestService(t, c)
	committed, err := svc.CommitCase(t.Context(), refundCase("case-skip", "retry-skip"))
	if err != nil {
		t.Fatalf("CommitCase: %v", err)
	}
	notice := committed.Tasks[0]
	deadline := testInstant.Add(48 * time.Hour)
	if _, err := svc.AcknowledgeNotice(t.Context(), notice.ID); err != nil {
		t.Fatalf("AcknowledgeNotice: %v", err)
	}
	lease, err := jobs.Claim(t.Context(), st, c, escalationKey(deadline), deadline)
	requireNoError(t, "claim", err)
	escalated, err := svc.escalateNotice(t.Context(), notice.ID, lease, "req-skip")
	if err != nil {
		t.Fatalf("escalateNotice acknowledged: %v", err)
	}
	if escalated {
		t.Fatal("escalateNotice acknowledged = true, want false")
	}
	if escalated, err := svc.escalateNotice(t.Context(), 999999, lease, "req-missing"); err != nil || escalated {
		t.Fatalf("escalateNotice missing = %v, %v; want false, nil", escalated, err)
	}
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return markEscalated(ctx, tx, 999999, deadline, "evt-missing")
	})
	if err == nil {
		t.Fatal("markEscalated missing row = nil, want error")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := svc.RunDaily(canceled, "req-canceled"); !errors.Is(err, context.Canceled) {
		t.Fatalf("RunDaily canceled error = %v, want context.Canceled", err)
	}
	st.Close()
	if _, err := svc.RunDaily(t.Context(), "req-closed"); err == nil {
		t.Fatal("RunDaily closed store = nil, want error")
	}
}

func installFailureTrigger(t *testing.T, db *store.Store, table, name string) {
	t.Helper()
	_, err := db.Exec(t.Context(),
		`CREATE FUNCTION `+name+`() RETURNS trigger LANGUAGE plpgsql AS $$
		 BEGIN RAISE EXCEPTION 'forced failure'; END; $$`)
	if err != nil {
		t.Fatalf("create failure function: %v", err)
	}
	_, err = db.Exec(t.Context(),
		`CREATE TRIGGER `+name+` BEFORE UPDATE ON `+table+
			` FOR EACH ROW EXECUTE FUNCTION `+name+`()`)
	if err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}
}

func dropFailureTrigger(t *testing.T, db *store.Store, table, trigger, function string) {
	t.Helper()
	if _, err := db.Exec(t.Context(), `DROP TRIGGER `+trigger+` ON `+table); err != nil {
		t.Fatalf("drop failure trigger: %v", err)
	}
	if _, err := db.Exec(t.Context(), `DROP FUNCTION `+function+`()`); err != nil {
		t.Fatalf("drop failure function: %v", err)
	}
}
