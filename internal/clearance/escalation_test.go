package clearance

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestE1cCase2DailyJobEscalatesOnlyUnacknowledgedTaskOnceAtDeadline(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	logger, logs := captureLogger()
	svc, st, _ := newTestService(t, c, WithLogger(logger))
	acked, err := svc.CommitCase(t.Context(), refundCase("case-escalate-acked", "retry-acked"))
	if err != nil {
		t.Fatalf("CommitCase acked: %v", err)
	}
	open, err := svc.CommitCase(t.Context(), refundCase("case-escalate-open", "retry-open"))
	if err != nil {
		t.Fatalf("CommitCase open: %v", err)
	}
	c.Advance(time.Hour)
	if _, err := svc.AcknowledgeNotice(t.Context(), acked.Tasks[0].ID); err != nil {
		t.Fatalf("AcknowledgeNotice: %v", err)
	}
	deadline := testInstant.Add(48 * time.Hour)
	c.Advance(48*time.Hour - time.Hour)
	if !c.Now().Equal(deadline) {
		t.Fatalf("clock = %v, want deadline %v", c.Now(), deadline)
	}
	first, err := svc.RunDaily(t.Context(), "daily-run-1")
	if err != nil {
		t.Fatalf("first RunDaily: %v", err)
	}
	if first.Escalated != 1 || first.Due != 1 {
		t.Fatalf("first result = %+v, want due=1 escalated=1", first)
	}
	second, err := svc.RunDaily(t.Context(), "daily-run-2")
	if err != nil {
		t.Fatalf("second RunDaily: %v", err)
	}
	if second.Escalated != 0 || second.Due != 0 {
		t.Fatalf("second result = %+v, want no work", second)
	}
	c.Advance(24 * time.Hour)
	third, err := svc.RunDaily(t.Context(), "daily-run-3")
	if err != nil {
		t.Fatalf("third RunDaily: %v", err)
	}
	if third.Escalated != 0 {
		t.Fatalf("later result = %+v, want no escalation", third)
	}

	counts := scalarCount(t, st,
		`SELECT count(*) FROM task_notice WHERE acknowledgement_state = 'pending' AND escalation_state = 'escalated'`)
	if counts != 1 {
		t.Fatalf("escalated unacknowledged rows = %d, want 1", counts)
	}
	if got := scalarCount(t, st,
		`SELECT count(*) FROM task_notice WHERE id = $1 AND acknowledgement_state = 'acknowledged' AND escalation_state = 'pending'`,
		acked.Tasks[0].ID); got != 1 {
		t.Fatalf("acknowledged notice state = %d, want acknowledged and not escalated", got)
	}
	escalated, err := svc.GetNotice(t.Context(), open.Tasks[0].ID)
	if err != nil {
		t.Fatalf("GetNotice open: %v", err)
	}
	if escalated.EscalationState != EscalationEscalated || escalated.EscalatedAt == nil ||
		!escalated.EscalatedAt.Equal(deadline) || escalated.EscalationEventID == "" {
		t.Fatalf("escalated notice = %+v", escalated)
	}
	events := readOutboxEvents(t, st)
	if len(events) != 1 {
		t.Fatalf("escalation outbox rows = %d, want 1", len(events))
	}
	event := events[0]
	if event.ID != outbox.TaskEscalationEventID(escalated.IdempotencyKey) ||
		event.ID != escalated.EscalationEventID || event.Type != outbox.EventType(outbox.ActionTaskEscalated) ||
		event.Subject != "task-notice:"+escalated.IdempotencyKey ||
		event.Data.IdempotencyKey != escalated.IdempotencyKey ||
		event.Data.CaseReference != escalated.CaseRef ||
		event.Data.Destination != DestinationAccounting || event.Data.TaskAction != ActionRefund ||
		!event.Time.Equal(deadline) || event.Sequence != 1 || event.Data.TaskNoticeID != escalated.ID {
		t.Fatalf("escalation event = %+v", event)
	}
	if event.Data.TaskDeadline == nil || !event.Data.TaskDeadline.Equal(deadline) {
		t.Fatalf("event deadline = %v, want %v", event.Data.TaskDeadline, deadline)
	}
	if !strings.Contains(logs.String(), "task notice escalated") ||
		!strings.Contains(logs.String(), "task notice escalation run completed") ||
		!strings.Contains(logs.String(), "escalated=1") {
		t.Fatalf("escalation logs = %q", logs.String())
	}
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
	if events := readOutboxEvents(t, st); len(events) != 0 {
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
	if events := readOutboxEvents(t, st); len(events) != 0 {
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
	if events := readOutboxEvents(t, st); len(events) != 1 {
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
	if events := readOutboxEvents(t, st); len(events) != 0 {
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
	events := readOutboxEvents(t, st)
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
	if events := readOutboxEvents(t, st); len(events) != 1 {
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
	if events := readOutboxEvents(t, st); len(events) != 1 {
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
	escalated, err := svc.escalateNotice(t.Context(), notice.ID, deadline, "req-skip")
	if err != nil {
		t.Fatalf("escalateNotice acknowledged: %v", err)
	}
	if escalated {
		t.Fatal("escalateNotice acknowledged = true, want false")
	}
	if escalated, err := svc.escalateNotice(t.Context(), 999999, deadline, "req-missing"); err != nil || escalated {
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
