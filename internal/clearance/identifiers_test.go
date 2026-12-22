package clearance

import (
	"encoding/json"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func TestTaskAliasesForCase301ApplyOneTask(t *testing.T) {
	t.Parallel()
	c := newStepClock(testInstant)
	_, st, _ := newTestService(t, c)
	consumer, err := NewTaskConsumer(st, c, DestinationAccounting)
	requireNoError(t, "consumer", err)
	key := TaskIdempotencyKey("301", "retry", DestinationAccounting, ActionRefund)
	for id, fields := range map[string]string{
		"legacy":  `"case_ref":"301","task_action":"refund","task_deadline":"2026-12-17T12:00:00Z"`,
		"current": `"case_reference":"301","task_payload":{"action":"refund","deadline":"2026-12-17T12:00:00Z"}`,
	} {
		raw := []byte(`{"schema_version":1,"task_id":7,"destination":"accounting","ordering_key":"case:301","idempotency_key":"` + key + `",` + fields + `}`)
		task, err := outbox.DecodeTaskEventPayload(raw)
		requireNoError(t, "decode", err)
		if got := TaskIdempotencyKey(task.Payload.CaseReference, "retry", task.Destination, task.Payload.Action); got != key {
			t.Fatalf("business key = %q, want %q", got, key)
		}
		event := outbox.Event{ID: id, Type: outbox.TaskEventType, Subject: task.OrderingKey}
		requireNoError(t, "event", json.Unmarshal(raw, &event.Data))
		requireNoError(t, "receive", consumer.Receive(t.Context(), DestinationAccounting, event))
	}
	var count int
	requireNoError(t, "count", st.QueryRow(t.Context(), `SELECT count(*) FROM receiver_applied_change WHERE receiver = $1`, DestinationAccounting).Scan(&count))
	if count != 1 {
		t.Fatalf("applied %d tasks, want 1", count)
	}
}
