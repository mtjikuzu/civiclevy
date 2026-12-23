package clearance

import (
	"strconv"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type producerResult struct {
	st     *store.Store
	notice TaskNotice
	events []outbox.Event
}

// Registration creates every task notice through CommitCaseTx and EnqueueTaskTx.
// Each case commits twice and checks the durable rows the producer relies on:
// the stored notice, the creation audit row and the task events.
func TestE1cProducerDetailIsStoredOnceAndReplaysCreateNothing(t *testing.T) {
	t.Parallel()
	at := testInstant.Add(-3 * time.Hour)
	deadline := testInstant.Add(5 * 24 * time.Hour)
	cases := []struct {
		name       string
		cmd        CaseCommand
		wantEvents int
		check      func(t *testing.T, got producerResult)
	}{
		{
			name: "task about another case carries its own detail",
			cmd: CaseCommand{
				Reference: "sc-route-case-9", RetryKey: "route", At: at,
				Tasks: []TaskRequest{{
					Destination: DestinationAccounting, Action: ActionRefund,
					TaskDetail: TaskDetail{
						SubjectRef: "case-9", Deadline: deadline,
						EventType: outbox.RefundClearanceEventType, CorrelationReference: "owner-notice-1",
						BasisReference: "basis-1", TaxType: "vat", Registration: "reg-1",
						RefundReference: "refund-1",
					},
				}},
			},
			wantEvents: 1,
			check: func(t *testing.T, got producerResult) {
				t.Helper()
				notice := got.notice
				requireEqual(t, "stored case", notice.CaseRef, "sc-route-case-9")
				requireEqual(t, "key scoped to the subject case", notice.IdempotencyKey,
					TaskIdempotencyKey("case-9", "route", DestinationAccounting, ActionRefund))
				requireTrue(t, "stored deadline", notice.Deadline.Equal(deadline))
				requireTrue(t, "created at the producer time", notice.CreatedAt.Equal(at))
				event := got.events[0]
				requireEqual(t, "event type", event.Type, outbox.RefundClearanceEventType)
				requireEqual(t, "ordering subject", event.Subject, TaskOrderingKey("case-9"))
				requireEqual(t, "correlation", event.Data.CorrelationReference, "owner-notice-1")
				requireEqual(t, "basis", event.Data.BasisReference, "basis-1")
				payload := event.Data.TaskPayload
				requireTrue(t, "payload", payload != nil && payload.CaseReference == "case-9" &&
					payload.TaxType == "vat" && payload.Registration == "reg-1" &&
					payload.RefundReference == "refund-1" && payload.Deadline.Equal(deadline))
			},
		},
		{
			name: "owner notice event id stands in for a missing correlation",
			cmd: CaseCommand{
				Reference: "sc-return-case-9", RetryKey: "return", At: at,
				Tasks: []TaskRequest{{
					Destination: DestinationFiling, Action: "post_return",
					TaskDetail: TaskDetail{Deadline: deadline, OwnerNoticeEventID: "owner-event-7"},
				}},
			},
			wantEvents: 1,
			check: func(t *testing.T, got producerResult) {
				t.Helper()
				requireEqual(t, "correlation falls back to the owner notice", got.events[0].Data.CorrelationReference, "owner-event-7")
			},
		},
		{
			name: "queue only task records the notice and routes no event",
			cmd: CaseCommand{
				Reference: "sc-expiry-1", RetryKey: "expiry", At: at,
				Tasks: []TaskRequest{{
					Destination: "case_officer", Action: "expiry_review",
					TaskDetail: TaskDetail{Deadline: deadline, QueueOnly: true},
				}},
			},
			wantEvents: 0,
			check: func(t *testing.T, got producerResult) {
				t.Helper()
				requireEqual(t, "destination", got.notice.Destination, "case_officer")
				requireEqual(t, "acknowledgement", got.notice.AcknowledgementState, AcknowledgementPending)
			},
		},
		{
			name: "already escalated task keeps its key and routes no task event",
			cmd: CaseCommand{
				Reference: "app-1", RetryKey: "registration_review:app-1:1", At: at,
				Tasks: []TaskRequest{{
					Destination: "supervisor", Action: "registration_review",
					TaskDetail: TaskDetail{
						IdempotencyKey: "registration_review:app-1:1", Deadline: deadline,
						EscalatedEventID: outbox.TaskEscalationEventID("registration_review:app-1:1"),
					},
				}},
			},
			wantEvents: 0,
			check: func(t *testing.T, got producerResult) {
				t.Helper()
				notice := got.notice
				requireEqual(t, "explicit key", notice.IdempotencyKey, "registration_review:app-1:1")
				requireEqual(t, "escalation state", notice.EscalationState, EscalationEscalated)
				requireEqual(t, "escalation event id", notice.EscalationEventID,
					outbox.TaskEscalationEventID("registration_review:app-1:1"))
				requireTrue(t, "escalated at the producer time", notice.EscalatedAt != nil && notice.EscalatedAt.Equal(at))
				requireEqual(t, "due for the escalation job", int64(len(mustDue(t, got.st, testInstant.Add(30*24*time.Hour), 10))), int64(0))
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc, st, _ := newTestService(t, clock.NewFixedClock(testInstant))
			first, err := svc.commitCase(t.Context(), tc.cmd)
			requireNoError(t, "first commit", err)
			second, err := svc.commitCase(t.Context(), tc.cmd)
			requireNoError(t, "replayed commit", err)
			requireEqual(t, "replay returns the same notice", second.Tasks[0].ID, first.Tasks[0].ID)
			requireEqual(t, "case rows", scalarCount(t, st, `SELECT count(*) FROM clearance_case`), int64(1))
			requireEqual(t, "notice rows", scalarCount(t, st, `SELECT count(*) FROM task_notice`), int64(1))
			wantState := "pending"
			if tc.cmd.Tasks[0].EscalatedEventID != "" {
				wantState = EscalationEscalated
			}
			requireEqual(t, "creation audit rows", scalarCount(t, st,
				`SELECT count(*) FROM mutation_audit
				 WHERE target_kind = 'task_notice' AND action = 'task_enqueued' AND target = $1
				   AND version_reference = $2 AND correlation_reference = $3`,
				strconv.FormatInt(first.Tasks[0].ID, 10),
				strconv.FormatInt(first.Tasks[0].ID, 10)+"@"+wantState,
				tc.cmd.Tasks[0].CorrelationReference), int64(1))
			events := append(outboxEventsOfType(t, st, outbox.TaskEventType),
				outboxEventsOfType(t, st, outbox.RefundClearanceEventType)...)
			requireEqual(t, "task events", int64(len(events)), int64(tc.wantEvents))
			tc.check(t, producerResult{st: st, notice: first.Tasks[0], events: events})
		})
	}
}
