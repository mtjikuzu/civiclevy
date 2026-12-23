package clearance

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestE1cTaskIdempotencyKeyIsStableAndScoped(t *testing.T) {
	t.Parallel()
	base := TaskIdempotencyKey("case-1", "retry-1", DestinationAccounting, ActionRefund)
	if base == "" || !strings.HasPrefix(base, "task-") {
		t.Fatalf("idempotency key = %q", base)
	}
	if again := TaskIdempotencyKey("case-1", "retry-1", DestinationAccounting, ActionRefund); again != base {
		t.Fatalf("same inputs key = %q, want %q", again, base)
	}
	different := []string{
		TaskIdempotencyKey("case-2", "retry-1", DestinationAccounting, ActionRefund),
		TaskIdempotencyKey("case-1", "retry-2", DestinationAccounting, ActionRefund),
		TaskIdempotencyKey("case-1", "retry-1", "audit", ActionRefund),
		TaskIdempotencyKey("case-1", "retry-1", DestinationAccounting, "review"),
		TaskIdempotencyKey("case-1|retry", "1", DestinationAccounting, ActionRefund),
	}
	for _, key := range different {
		if key == base {
			t.Fatalf("changed task identity reused key %q", key)
		}
	}
}

func TestE1cCase1RetriedCommitRoutesOneLinkedRefundTask(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(testInstant)
	svc, st, _ := newTestService(t, c)

	first, err := svc.commitCase(t.Context(), refundCase("case-refund-1", "retry-refund-1"))
	if err != nil {
		t.Fatalf("first CommitCase: %v", err)
	}
	second, err := svc.commitCase(t.Context(), refundCase("case-refund-1", "retry-refund-1"))
	if err != nil {
		t.Fatalf("second CommitCase: %v", err)
	}
	if len(first.Tasks) != 1 || len(second.Tasks) != 1 {
		t.Fatalf("task counts = %d/%d, want 1/1", len(first.Tasks), len(second.Tasks))
	}
	notice := first.Tasks[0]
	if second.Tasks[0].ID != notice.ID || second.Tasks[0].IdempotencyKey != notice.IdempotencyKey {
		t.Fatalf("retried commit returned different notice: %+v vs %+v", second.Tasks[0], notice)
	}
	if got := scalarCount(t, st, `SELECT count(*) FROM task_notice`); got != 1 {
		t.Fatalf("task_notice rows = %d, want 1", got)
	}
	if got := scalarCount(t, st, `SELECT count(*) FROM clearance_case`); got != 1 {
		t.Fatalf("clearance_case rows = %d, want 1", got)
	}
	wantDeadline := testInstant.Add(48 * time.Hour)
	if !notice.Deadline.Equal(wantDeadline) {
		t.Fatalf("deadline = %v, want %v", notice.Deadline, wantDeadline)
	}
	if notice.CaseRef != "case-refund-1" || notice.Destination != DestinationAccounting ||
		notice.Action != ActionRefund || notice.AcknowledgementState != AcknowledgementPending ||
		notice.EscalationState != EscalationPending || notice.AcknowledgedAt != nil || notice.EscalatedAt != nil {
		t.Fatalf("notice = %+v", notice)
	}
	if notice.IdempotencyKey != TaskIdempotencyKey("case-refund-1", "retry-refund-1", DestinationAccounting, ActionRefund) {
		t.Fatalf("idempotency key = %q", notice.IdempotencyKey)
	}
	if !notice.CreatedAt.Equal(testInstant) || !notice.UpdatedAt.Equal(testInstant) {
		t.Fatalf("timestamps = %v/%v", notice.CreatedAt, notice.UpdatedAt)
	}
	if got := scalarCount(t, st,
		`SELECT count(*) FROM task_notice WHERE id = $1 AND case_ref = 'case-refund-1' AND destination = 'accounting' AND action = 'refund'`,
		notice.ID); got != 1 {
		t.Fatalf("linked task row = %d, want 1", got)
	}
}

func TestE1cRetriedEnqueueReturnsExistingNoticeAndRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(testInstant)
	svc, st, pack := newTestService(t, c)
	_, err := svc.commitCase(t.Context(), refundCase("case-enqueue-1", "retry-enqueue-1"))
	requireNoError(t, "CommitCase", err)
	request := EnqueueRequest{
		CaseRef: "case-enqueue-1", RetryKey: "retry-enqueue-1",
		Destination: DestinationAccounting, Action: ActionRefund,
	}
	existing := assertRetriedEnqueue(t, svc, st, request)
	assertEnqueueInTxRetry(t, svc, st, request, existing)
	assertFreshEnqueue(t, svc, st, request, existing)
	assertInvalidEnqueueInputs(t, svc, st, request)
	assertSLADeadlines(t, st, c, pack)
}

func assertRetriedEnqueue(t *testing.T, svc *Service, st *store.Store, request EnqueueRequest) TaskNotice {
	t.Helper()
	existing, created, err := svc.enqueueTask(t.Context(), request)
	requireNoError(t, "EnqueueTask retry", err)
	requireTrue(t, "retried EnqueueTask created", !created)
	requireEqual(t, "existing case ref", existing.CaseRef, request.CaseRef)
	requireTrue(t, "existing id set", existing.ID != 0)
	requireEqual(t, "task_notice rows", scalarCount(t, st, `SELECT count(*) FROM task_notice`), int64(1))
	return existing
}

func assertEnqueueInTxRetry(t *testing.T, svc *Service, st *store.Store, request EnqueueRequest, existing TaskNotice) {
	t.Helper()
	var inTx TaskNotice
	var txCreated bool
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var enqueueErr error
		inTx, txCreated, enqueueErr = svc.EnqueueTaskTx(ctx, tx, request)
		return enqueueErr
	})
	requireNoError(t, "EnqueueTaskTx retry", err)
	requireTrue(t, "EnqueueTaskTx created", !txCreated)
	requireEqual(t, "EnqueueTaskTx notice id", inTx.ID, existing.ID)
}

func assertFreshEnqueue(t *testing.T, svc *Service, st *store.Store, request EnqueueRequest, existing TaskNotice) {
	t.Helper()
	different := request
	different.RetryKey = "retry-enqueue-2"
	fresh, freshCreated, err := svc.enqueueTask(t.Context(), different)
	requireNoError(t, "EnqueueTask new retry", err)
	requireTrue(t, "fresh notice created", freshCreated)
	requireTrue(t, "fresh notice id differs", fresh.ID != existing.ID)
	requireTrue(t, "fresh idempotency key differs", fresh.IdempotencyKey != existing.IdempotencyKey)
	requireEqual(t, "task_notice rows after new retry", scalarCount(t, st, `SELECT count(*) FROM task_notice`), int64(2))
}

func assertInvalidEnqueueInputs(t *testing.T, svc *Service, st *store.Store, request EnqueueRequest) {
	t.Helper()
	invalid := []EnqueueRequest{
		{},
		{RetryKey: "k", Destination: "d", Action: "a"},
		{CaseRef: "c", Destination: "d", Action: "a"},
		{CaseRef: "c", RetryKey: "k", Action: "a"},
		{CaseRef: "c", RetryKey: "k", Destination: "d"},
		{CaseRef: " ", RetryKey: "k", Destination: "d", Action: "a"},
	}
	for i, req := range invalid {
		_, _, err := svc.enqueueTask(t.Context(), req)
		requireTrue(t, "invalid enqueue error", err != nil && errors.Is(err, ErrInvalidTaskNotice))
		_ = i
	}
	_, _, err := svc.EnqueueTaskTx(t.Context(), nil, request)
	requireTrue(t, "EnqueueTaskTx nil tx", err != nil)
	_, err = svc.commitCase(t.Context(), CaseCommand{})
	requireTrue(t, "empty case command", err != nil && errors.Is(err, ErrInvalidTaskNotice))
	_, err = svc.commitCase(t.Context(), CaseCommand{
		Reference: "case-bad", RetryKey: "r", Tasks: []TaskRequest{{Destination: " "}},
	})
	requireTrue(t, "invalid task command", err != nil && errors.Is(err, ErrInvalidTaskNotice))
	requireEqual(t, "invalid case rows", scalarCount(t, st, `SELECT count(*) FROM clearance_case WHERE reference = 'case-bad'`), int64(0))
}

func assertSLADeadlines(t *testing.T, st *store.Store, c clock.Clock, pack *countrypack.Pack) {
	t.Helper()
	custom := *pack
	custom.Scheduling.TaskNoticeSLADays = 3
	customSvc := NewService(st, &custom, c)
	customCase, err := customSvc.commitCase(t.Context(), refundCase("case-custom", "retry-custom"))
	requireNoError(t, "custom SLA CommitCase", err)
	requireTrue(t, "custom deadline", customCase.Tasks[0].Deadline.Equal(testInstant.Add(72*time.Hour)))
	fallbackSvc := NewService(st, nil, c)
	fallbackCase, err := fallbackSvc.commitCase(t.Context(), refundCase("case-fallback", "retry-fallback"))
	requireNoError(t, "fallback SLA CommitCase", err)
	requireTrue(t, "fallback deadline", fallbackCase.Tasks[0].Deadline.Equal(testInstant.Add(48*time.Hour)))
}

func TestE1cAcknowledgementIsIdempotentAndPreservesFirstTimestamp(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, _ := newTestService(t, c)
	committed, err := svc.commitCase(t.Context(), refundCase("case-ack-1", "retry-ack-1"))
	if err != nil {
		t.Fatalf("CommitCase: %v", err)
	}
	notice := committed.Tasks[0]
	c.Advance(time.Hour)
	firstAck := c.Now()
	first, err := svc.AcknowledgeNotice(t.Context(), notice.ID)
	if err != nil {
		t.Fatalf("first AcknowledgeNotice: %v", err)
	}
	if first.AcknowledgementState != AcknowledgementAcknowledged || first.AcknowledgedAt == nil ||
		!first.AcknowledgedAt.Equal(firstAck) {
		t.Fatalf("first acknowledgement = %+v", first)
	}
	if first.EscalationState != EscalationPending || first.EscalatedAt != nil {
		t.Fatalf("acknowledgement changed escalation: %+v", first)
	}
	c.Advance(time.Hour)
	second, err := svc.AcknowledgeNotice(t.Context(), notice.ID)
	if err != nil {
		t.Fatalf("second AcknowledgeNotice: %v", err)
	}
	if second.AcknowledgedAt == nil || !second.AcknowledgedAt.Equal(firstAck) {
		t.Fatalf("second acknowledgement timestamp = %v, want %v", second.AcknowledgedAt, firstAck)
	}
	if got := scalarCount(t, st,
		`SELECT count(*) FROM task_notice WHERE id = $1 AND acknowledged_at = $2 AND acknowledgement_state = 'acknowledged'`,
		notice.ID, firstAck); got != 1 {
		t.Fatalf("stored acknowledgement rows = %d, want 1", got)
	}
	read, err := svc.GetNotice(t.Context(), notice.ID)
	if err != nil {
		t.Fatalf("GetNotice: %v", err)
	}
	if !read.AcknowledgedAt.Equal(firstAck) {
		t.Fatalf("GetNotice acknowledged_at = %v, want %v", read.AcknowledgedAt, firstAck)
	}
	if _, err := svc.AcknowledgeNotice(t.Context(), 999999); !errors.Is(err, ErrTaskNoticeNotFound) {
		t.Fatalf("unknown notice error = %v, want ErrTaskNoticeNotFound", err)
	}
	if _, err := svc.AcknowledgeNotice(t.Context(), 0); !errors.Is(err, ErrInvalidTaskNotice) {
		t.Fatalf("zero notice error = %v, want ErrInvalidTaskNotice", err)
	}
	if _, err := svc.GetNotice(t.Context(), 0); !errors.Is(err, ErrInvalidTaskNotice) {
		t.Fatalf("GetNotice zero error = %v, want ErrInvalidTaskNotice", err)
	}
	if _, err := svc.GetNotice(t.Context(), 999999); !errors.Is(err, ErrTaskNoticeNotFound) {
		t.Fatalf("GetNotice unknown error = %v, want ErrTaskNoticeNotFound", err)
	}
}

func TestE1cDueSelectionIsBoundedByDeadlineAndLimit(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	svc, st, _ := newTestService(t, c)
	a, err := svc.commitCase(t.Context(), refundCase("case-due-a", "retry-due-a"))
	if err != nil {
		t.Fatalf("CommitCase a: %v", err)
	}
	c.Advance(time.Hour)
	b, err := svc.commitCase(t.Context(), refundCase("case-due-b", "retry-due-b"))
	if err != nil {
		t.Fatalf("CommitCase b: %v", err)
	}
	deadlineA := testInstant.Add(48 * time.Hour)
	if got := len(mustDue(t, st, deadlineA.Add(-time.Second), 10)); got != 0 {
		t.Fatalf("due before deadline = %d, want 0", got)
	}
	due := mustDue(t, st, deadlineA, 10)
	if len(due) != 1 || due[0].ID != a.Tasks[0].ID {
		t.Fatalf("due at first deadline = %+v, want only %d", due, a.Tasks[0].ID)
	}
	bDeadline := deadlineA.Add(time.Hour)
	due = mustDue(t, st, bDeadline, 1)
	if len(due) != 1 || due[0].ID != a.Tasks[0].ID {
		t.Fatalf("due limit 1 = %+v, want oldest %d", due, a.Tasks[0].ID)
	}
	if _, err := svc.AcknowledgeNotice(t.Context(), a.Tasks[0].ID); err != nil {
		t.Fatalf("AcknowledgeNotice a: %v", err)
	}
	due = mustDue(t, st, bDeadline, 0)
	if len(due) != 1 || due[0].ID != b.Tasks[0].ID {
		t.Fatalf("due default limit = %+v, want %d", due, b.Tasks[0].ID)
	}
	if _, err := DueForEscalation(t.Context(), nil, bDeadline, 10); err == nil {
		t.Fatal("DueForEscalation nil db = nil, want error")
	}
}

func mustDue(t *testing.T, st *store.Store, now time.Time, limit int) []TaskNotice {
	t.Helper()
	due, err := DueForEscalation(t.Context(), st, now, limit)
	if err != nil {
		t.Fatalf("DueForEscalation: %v", err)
	}
	return due
}

func TestE1cServiceRejectsUnavailableDependencies(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(testInstant)
	pack := testPack(t, c)
	svc := NewService(nil, pack, c)
	if _, err := svc.CommitCaseTx(t.Context(), nil, refundCase("case-none", "retry-none")); err == nil {
		t.Fatal("CommitCaseTx without transaction = nil, want error")
	}
	if _, _, err := svc.EnqueueTaskTx(t.Context(), nil, EnqueueRequest{
		CaseRef: "c", RetryKey: "r", Destination: "d", Action: "a",
	}); err == nil {
		t.Fatal("EnqueueTaskTx without transaction = nil, want error")
	}
	if _, err := svc.AcknowledgeNotice(t.Context(), 1); err == nil {
		t.Fatal("AcknowledgeNotice without store = nil, want error")
	}
	if _, err := svc.GetNotice(t.Context(), 1); err == nil {
		t.Fatal("GetNotice without store = nil, want error")
	}
	if _, err := svc.RunDaily(t.Context(), "req-none"); err == nil {
		t.Fatal("RunDaily without store = nil, want error")
	}
	if _, err := svc.EscalateDue(t.Context(), testInstant, "req-none"); err == nil {
		t.Fatal("EscalateDue without store = nil, want error")
	}
	if _, err := svc.RunScheduledDaily(t.Context(), "req-none"); err == nil {
		t.Fatal("RunScheduledDaily without store = nil, want error")
	}
	if NewService(nil, nil, nil) == nil {
		t.Fatal("NewService returned nil")
	}
}
