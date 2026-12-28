package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func sampleTaskEvent() TaskEvent {
	return TaskEvent{
		SchemaVersion:  TaskEventSchemaVersion,
		TaskID:         42,
		Destination:    TaskDestinationAccounting,
		IdempotencyKey: "task-idem-1",
		OrderingKey:    "case:order-1",
		Payload: TaskPayload{
			CaseReference: "case-order-1",
			Action:        "refund",
			Deadline:      outboxTime.Add(48 * time.Hour),
		},
		Time: outboxTime,
	}
}

func TestTaskDestinationClosedSet(t *testing.T) {
	t.Parallel()
	names := TaskDestinationNames()
	requireEqual(t, "task destination count", len(names), 5)
	for _, destination := range names {
		requireTrue(t, "destination "+destination+" is in closed set", IsTaskDestination(destination))
	}
	requireTrue(t, "unknown destination rejected", !IsTaskDestination("warehouse"))
	requireTrue(t, "empty destination rejected", !IsTaskDestination(""))
	names[0] = "mutated"
	requireTrue(t, "destination names copy isolated", TaskDestinationNames()[0] == TaskDestinationFiling)
}

func TestAppendTaskEventVersionedIdempotentAndTransactional(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistryAdmin(t)
	first := sampleTaskEvent()
	appended, err := AppendTaskEvent(t.Context(), s, first)
	requireNoError(t, "AppendTaskEvent first", err)
	requireEqual(t, "event id", appended.ID, TaskEventID(first.IdempotencyKey))
	requireEqual(t, "event type", appended.Type, TaskEventType)
	requireEqual(t, "event subject", appended.Subject, first.OrderingKey)
	requireEqual(t, "event sequence", appended.Sequence, 1)
	requireEqual(t, "event schema version", appended.Data.SchemaVersion, TaskEventSchemaVersion)
	requireEqual(t, "event task id", appended.Data.TaskID, first.TaskID)
	requireEqual(t, "event destination", appended.Data.Destination, first.Destination)
	requireEqual(t, "event idempotency key", appended.Data.IdempotencyKey, first.IdempotencyKey)
	requireEqual(t, "event ordering key", appended.Data.OrderingKey, first.OrderingKey)
	requireTrue(t, "event payload stored", appended.Data.TaskPayload != nil &&
		appended.Data.TaskPayload.CaseReference == first.Payload.CaseReference &&
		appended.Data.TaskPayload.Action == first.Payload.Action &&
		appended.Data.TaskPayload.Deadline.Equal(first.Payload.Deadline))

	replay, err := AppendTaskEvent(t.Context(), s, first)
	requireNoError(t, "AppendTaskEvent replay", err)
	requireEqual(t, "replayed event id", replay.ID, appended.ID)
	requireEqual(t, "replayed event sequence", replay.Sequence, 1)

	second := sampleTaskEvent()
	second.IdempotencyKey = "task-idem-2"
	second.TaskID = 43
	second.Payload.Action = "adjustment"
	secondEvent, err := AppendTaskEvent(t.Context(), s, second)
	requireNoError(t, "AppendTaskEvent second", err)
	requireEqual(t, "second event sequence", secondEvent.Sequence, 2)
	requireEqual(t, "stored task events", len(readStoredEvents(t, s, first.OrderingKey)), 2)

	third := sampleTaskEvent()
	third.IdempotencyKey = "task-idem-rolled-back"
	err = s.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, appendErr := AppendTaskEvent(ctx, tx, third); appendErr != nil {
			return appendErr
		}
		return errors.New("forced rollback")
	})
	requireTrue(t, "rolled-back append error", err != nil)
	requireEqual(t, "stored task events after rollback", len(readStoredEvents(t, s, first.OrderingKey)), 2)

	requireNoError(t, "create outbox failure function", func() error {
		_, execErr := s.Exec(t.Context(), `CREATE FUNCTION fail_e1d_task_event_insert() RETURNS trigger
			LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'forced task event failure'; END; $$`)
		if execErr != nil {
			return execErr
		}
		_, execErr = s.Exec(t.Context(), `CREATE TRIGGER fail_e1d_task_event_insert
			BEFORE INSERT ON domain_events_outbox FOR EACH ROW
			EXECUTE FUNCTION fail_e1d_task_event_insert()`)
		return execErr
	}())
	fourth := sampleTaskEvent()
	fourth.IdempotencyKey = "task-idem-failing-insert"
	if _, err := AppendTaskEvent(t.Context(), s, fourth); err == nil {
		t.Fatal("AppendTaskEvent with failing insert = nil, want error")
	}
	s.Close()
	if _, err := AppendTaskEvent(t.Context(), s, sampleTaskEvent()); err == nil {
		t.Fatal("AppendTaskEvent on closed store = nil, want error")
	}
}

func TestAppendTaskEventRejectsInvalidAndUnsupportedPayloads(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistryAdmin(t)
	invalid := []struct {
		name   string
		want   string
		mutate func(*TaskEvent)
	}{
		{name: "unsupported version", want: "unsupported task event schema version 2", mutate: func(e *TaskEvent) { e.SchemaVersion = 2 }},
		{name: "missing version", want: "unsupported task event schema version 0", mutate: func(e *TaskEvent) { e.SchemaVersion = 0 }},
		{name: "missing task id", want: "task id", mutate: func(e *TaskEvent) { e.TaskID = 0 }},
		{name: "missing idempotency key", want: "missing identifier", mutate: func(e *TaskEvent) { e.IdempotencyKey = "" }},
		{name: "missing ordering key", want: "missing identifier", mutate: func(e *TaskEvent) { e.OrderingKey = "" }},
		{name: "missing time", want: "missing time", mutate: func(e *TaskEvent) { e.Time = time.Time{} }},
		{name: "missing destination", want: "missing destination", mutate: func(e *TaskEvent) { e.Destination = "" }},
		{name: "unknown destination", want: "unknown task destination", mutate: func(e *TaskEvent) { e.Destination = "warehouse" }},
		{name: "missing case reference", want: "invalid task event payload", mutate: func(e *TaskEvent) { e.Payload.CaseReference = "" }},
		{name: "missing action", want: "invalid task event payload", mutate: func(e *TaskEvent) { e.Payload.Action = "" }},
		{name: "missing deadline", want: "invalid task event payload", mutate: func(e *TaskEvent) { e.Payload.Deadline = time.Time{} }},
	}
	for i, tc := range invalid {
		e := sampleTaskEvent()
		e.IdempotencyKey = "invalid-" + string(rune('a'+i))
		tc.mutate(&e)
		_, err := AppendTaskEvent(t.Context(), s, e)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s error = %v, want containing %q", tc.name, err, tc.want)
		}
	}
	requireEqual(t, "invalid events stored", len(readStoredEvents(t, s, sampleTaskEvent().OrderingKey)), 0)
}

func TestReadAndDecodeTaskEventValidatePayload(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistryAdmin(t)
	appended, err := AppendTaskEvent(t.Context(), s, sampleTaskEvent())
	requireNoError(t, "AppendTaskEvent", err)
	task, err := ReadTaskEvent(appended)
	requireNoError(t, "ReadTaskEvent", err)
	requireEqual(t, "read event id", task.EventID, appended.ID)
	requireEqual(t, "read event type", task.EventType, appended.Type)
	requireEqual(t, "read event subject", task.Subject, appended.Subject)
	requireEqual(t, "read event sequence", task.Sequence, appended.Sequence)
	requireEqual(t, "read schema version", task.SchemaVersion, TaskEventSchemaVersion)
	requireEqual(t, "read task id", task.TaskID, sampleTaskEvent().TaskID)
	requireEqual(t, "read destination", task.Destination, TaskDestinationAccounting)
	requireEqual(t, "read idempotency key", task.IdempotencyKey, sampleTaskEvent().IdempotencyKey)
	requireEqual(t, "read ordering key", task.OrderingKey, sampleTaskEvent().OrderingKey)
	requireEqual(t, "read payload action", task.Payload.Action, "refund")

	invalid := []struct {
		name   string
		want   string
		mutate func(*Event)
	}{
		{name: "missing event id", want: "missing event id", mutate: func(e *Event) { e.ID = "" }},
		{name: "unsupported version", want: "unsupported task event schema version 9", mutate: func(e *Event) { e.Data.SchemaVersion = 9 }},
		{name: "missing task id", want: "task id", mutate: func(e *Event) { e.Data.TaskID = 0 }},
		{name: "missing idempotency key", want: "missing identifier", mutate: func(e *Event) { e.Data.IdempotencyKey = "" }},
		{name: "missing ordering key", want: "missing identifier", mutate: func(e *Event) { e.Data.OrderingKey = "" }},
		{name: "missing payload", want: "missing task payload", mutate: func(e *Event) { e.Data.TaskPayload = nil }},
		{name: "missing destination", want: "missing destination", mutate: func(e *Event) { e.Data.Destination = "" }},
		{name: "unknown destination", want: "unknown task destination", mutate: func(e *Event) { e.Data.Destination = "warehouse" }},
		{name: "invalid payload", want: "invalid task event payload", mutate: func(e *Event) { e.Data.TaskPayload.Action = "" }},
	}
	for _, tc := range invalid {
		bad := appended
		payloadCopy := *appended.Data.TaskPayload
		bad.Data.TaskPayload = &payloadCopy
		tc.mutate(&bad)
		_, err := ReadTaskEvent(bad)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s error = %v, want containing %q", tc.name, err, tc.want)
		}
	}

	decoded, err := DecodeTaskEventPayload([]byte(`{"schema_version":1,"task_id":7,"destination":"accounting",
		"idempotency_key":"task-decode","ordering_key":"case:decode",
		"task_payload":{"case_reference":"case-decode","action":"refund","deadline":"2026-12-17T12:00:00Z"}}`))
	requireNoError(t, "DecodeTaskEventPayload valid", err)
	requireEqual(t, "decoded task id", decoded.TaskID, int64(7))
	requireEqual(t, "decoded destination", decoded.Destination, TaskDestinationAccounting)

	decodeInvalid := []struct {
		name string
		raw  string
		want string
	}{
		{name: "invalid json", raw: `not-json`, want: "decode task event payload"},
		{name: "unsupported version", raw: `{"schema_version":99}`, want: "unsupported task event schema version 99"},
		{name: "missing task id", raw: `{"schema_version":1}`, want: "task id"},
		{name: "missing identifier", raw: `{"schema_version":1,"task_id":1}`, want: "missing identifier"},
		{name: "missing payload", raw: `{"schema_version":1,"task_id":1,"idempotency_key":"k","ordering_key":"o","destination":"accounting"}`, want: "missing task payload"},
		{name: "unknown destination", raw: `{"schema_version":1,"task_id":1,"idempotency_key":"k","ordering_key":"o","destination":"warehouse","task_payload":{"case_reference":"c","action":"refund","deadline":"2026-12-17T12:00:00Z"}}`, want: "unknown task destination"},
		{name: "missing destination", raw: `{"schema_version":1,"task_id":1,"idempotency_key":"k","ordering_key":"o","task_payload":{"case_reference":"c","action":"refund","deadline":"2026-12-17T12:00:00Z"}}`, want: "missing destination"},
		{name: "invalid payload", raw: `{"schema_version":1,"task_id":1,"idempotency_key":"k","ordering_key":"o","destination":"accounting","task_payload":{"case_reference":""}}`, want: "invalid task event payload"},
	}
	for _, tc := range decodeInvalid {
		_, err := DecodeTaskEventPayload([]byte(tc.raw))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s error = %v, want containing %q", tc.name, err, tc.want)
		}
	}

	raw, err := json.Marshal(TransitionData{SchemaVersion: 99})
	requireNoError(t, "marshal unknown version payload", err)
	_, err = DecodeTaskEventPayload(raw)
	requireTrue(t, "marshaled unknown version rejected", err != nil && strings.Contains(err.Error(), "unsupported task event schema version 99"))
}
