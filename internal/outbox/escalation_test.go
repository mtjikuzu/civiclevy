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

func sampleTaskEscalation() TaskEscalation {
	return TaskEscalation{
		NoticeID:       42,
		CaseReference:  "case-e1c-1",
		IdempotencyKey: "task-key-e1c",
		Destination:    "accounting",
		TaskAction:     "refund",
		Deadline:       outboxTime.Add(48 * time.Hour),
		Actor:          "principal-service",
		Office:         "A",
		RequestID:      "daily-run-2026-12-17",
		Time:           outboxTime,
	}
}

func TestTaskEscalationEventIDIsStableAndScoped(t *testing.T) {
	t.Parallel()
	base := TaskEscalationEventID("task-a")
	if !strings.HasPrefix(base, "esc-") || len(base) != len("esc-")+64 {
		t.Fatalf("escalation event id = %q", base)
	}
	if again := TaskEscalationEventID("task-a"); again != base {
		t.Fatalf("same key id = %q, want %q", again, base)
	}
	if different := TaskEscalationEventID("task-b"); different == base {
		t.Fatalf("different key reused id %q", different)
	}
}

func TestAppendTaskEscalationIsStableAndIdempotent(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	escalation := sampleTaskEscalation()
	first, err := AppendTaskEscalation(t.Context(), s, escalation)
	if err != nil {
		t.Fatalf("AppendTaskEscalation: %v", err)
	}
	if first.ID != TaskEscalationEventID(escalation.IdempotencyKey) ||
		first.Type != EventType(ActionTaskEscalated) ||
		first.Subject != "task-notice:"+escalation.IdempotencyKey ||
		first.Sequence != 1 || !first.Time.Equal(escalation.Time) ||
		first.Data.IdempotencyKey != escalation.IdempotencyKey ||
		first.Data.CaseReference != escalation.CaseReference ||
		first.Data.Destination != escalation.Destination ||
		first.Data.TaskAction != escalation.TaskAction ||
		first.Data.TaskNoticeID != escalation.NoticeID ||
		first.Data.TaskDeadline == nil || !first.Data.TaskDeadline.Equal(escalation.Deadline) ||
		first.Data.CorrelationReference != escalation.RequestID {
		t.Fatalf("escalation event = %+v", first)
	}
	escalation.Time = escalation.Time.Add(time.Hour)
	second, err := AppendTaskEscalation(t.Context(), s, escalation)
	if err != nil {
		t.Fatalf("second AppendTaskEscalation: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("second event id = %q, want %q", second.ID, first.ID)
	}
	rows := readStoredEvents(t, s, first.Subject)
	if len(rows) != 1 {
		t.Fatalf("stored escalation rows = %d, want 1", len(rows))
	}
	var envelope Event
	if err := json.Unmarshal(rows[0].envelope, &envelope); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if envelope.ID != first.ID || envelope.Data.IdempotencyKey != escalation.IdempotencyKey {
		t.Fatalf("stored envelope = %+v", envelope)
	}
}

func TestAppendTaskEscalationValidatesAndPropagatesErrors(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	valid := sampleTaskEscalation()
	invalid := []TaskEscalation{
		{CaseReference: "c", Destination: "d", TaskAction: "a", Deadline: outboxTime, Time: outboxTime},
		{IdempotencyKey: "k", Destination: "d", TaskAction: "a", Deadline: outboxTime, Time: outboxTime},
		{IdempotencyKey: "k", CaseReference: "c", TaskAction: "a", Deadline: outboxTime, Time: outboxTime},
		{IdempotencyKey: "k", CaseReference: "c", Destination: "d", Deadline: outboxTime, Time: outboxTime},
		{IdempotencyKey: "k", CaseReference: "c", Destination: "d", TaskAction: "a", Time: outboxTime},
		{IdempotencyKey: "k", CaseReference: "c", Destination: "d", TaskAction: "a", Deadline: outboxTime},
	}
	for i, input := range invalid {
		if _, err := AppendTaskEscalation(t.Context(), s, input); err == nil {
			t.Fatalf("invalid escalation %d = nil, want error", i)
		}
	}
	err := s.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := AppendTaskEscalation(ctx, tx, valid); err != nil {
			return err
		}
		return errors.New("forced rollback")
	})
	if err == nil {
		t.Fatal("WithTx = nil, want forced rollback error")
	}
	if rows := readStoredEvents(t, s, "task-notice:"+valid.IdempotencyKey); len(rows) != 0 {
		t.Fatalf("escalation rows after rollback = %d, want 0", len(rows))
	}
	s.Close()
	if _, err := AppendTaskEscalation(t.Context(), s, valid); err == nil {
		t.Fatal("AppendTaskEscalation closed store = nil, want error")
	}
}
