package payments

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func planSettledEventBody(t *testing.T, reference, journal string) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"schema_id": SchemaPlanSettled, "schema_version": 1,
		"plan_reference": reference, "journal_reference": journal,
		"accelerated_amount": "0.00",
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestDecodePlanSettledAcceptsVersionOneAndRejectsMalformedEvents(t *testing.T) {
	t.Parallel()
	valid := delivery.Event{
		ID: "evt-settled", Source: accountingcontract.Source,
		Type: accountingcontract.EventType(PlanSettledAction), Action: PlanSettledAction,
		Subject: "plan-1", Data: []byte(planSettledEventBody(t, "plan-1", "JRN-1")),
	}
	answer, keep, err := decodePlanSettled(valid)
	if err != nil || !keep || !answer.Standalone ||
		answer.EventID != "evt-settled" || answer.Message != PlanSettledAction ||
		answer.Reference != "plan-1" || answer.LedgerReference != "JRN-1" ||
		answer.Outcome != InstructionStateAnswered {
		t.Fatalf("decoded settlement = %+v, %t, %v", answer, keep, err)
	}
	cases := []struct {
		name   string
		mutate func(*delivery.Event)
	}{
		{"malformed json", func(e *delivery.Event) { e.Data = []byte("{") }},
		{"wrong schema", func(e *delivery.Event) {
			e.Data = []byte(`{"schema_id":"PlanUnwound","schema_version":1,"plan_reference":"plan-1","journal_reference":"JRN-1","accelerated_amount":"0.00"}`)
		}},
		{"missing plan", func(e *delivery.Event) { e.Data = []byte(planSettledEventBody(t, "", "JRN-1")) }},
		{"subject mismatch", func(e *delivery.Event) { e.Subject = "plan-2" }},
		{"missing journal", func(e *delivery.Event) { e.Data = []byte(planSettledEventBody(t, "plan-1", "")) }},
		{"missing accelerated amount", func(e *delivery.Event) {
			e.Data = []byte(`{"schema_id":"PlanSettled","schema_version":1,"plan_reference":"plan-1","journal_reference":"JRN-1"}`)
		}},
	}
	for _, tc := range cases {
		event := valid
		tc.mutate(&event)
		if _, keep, err := decodePlanSettled(event); keep || !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("%s: keep=%t err=%v, want malformed payload", tc.name, keep, err)
		}
	}
}

func TestAnswerConsumerStandaloneSkipsInstructionRow(t *testing.T) {
	t.Parallel()
	called := false
	consumer := &AnswerConsumer{handlers: map[string]InstructionAnswerHandler{
		PlanSettledAction: func(_ context.Context, _ pgx.Tx, answer InstructionAnswer) error {
			called = answer.Reference == "plan-1"
			return nil
		},
	}}
	answer := InstructionAnswer{Standalone: true, Message: PlanSettledAction, Reference: "plan-1"}
	if err := consumer.apply(t.Context(), nil, answer, time.Time{}); err != nil || !called {
		t.Fatalf("standalone handler called=%t err=%v", called, err)
	}
	without := &AnswerConsumer{handlers: map[string]InstructionAnswerHandler{}}
	if err := without.apply(t.Context(), nil, answer, time.Time{}); err != nil {
		t.Fatalf("standalone without handler = %v", err)
	}
}

func TestPlanApplySettlementAnswerMovesOnlyActiveOrGracePlans(t *testing.T) {
	t.Parallel()
	base := Plan{Reference: "plan-1", State: PlanStateActive, Revision: 4}
	cases := []struct {
		name     string
		plan     Plan
		answer   InstructionAnswer
		state    string
		changed  bool
		conflict bool
	}{
		{"active", base, InstructionAnswer{Reference: "plan-1"}, PlanStateCompleted, true, false},
		{"in grace", Plan{Reference: "plan-1", State: PlanStateInGrace, Revision: 7},
			InstructionAnswer{Reference: "plan-1"}, PlanStateCompleted, true, false},
		{"already completed", Plan{Reference: "plan-1", State: PlanStateCompleted, Revision: 5},
			InstructionAnswer{Reference: "plan-1"}, PlanStateCompleted, false, false},
		{"draft", Plan{Reference: "plan-1", State: PlanStateDraft, Revision: 1},
			InstructionAnswer{Reference: "plan-1"}, PlanStateDraft, false, false},
		{"terminated", Plan{Reference: "plan-1", State: PlanStateTerminated, Revision: 3},
			InstructionAnswer{Reference: "plan-1"}, PlanStateTerminated, false, false},
		{"other plan", base, InstructionAnswer{Reference: "plan-2"}, PlanStateActive, false, true},
	}
	for _, tc := range cases {
		got, changed, err := planApplySettlementAnswer(tc.plan, tc.answer)
		if tc.conflict {
			if !errors.Is(err, domain.ErrConflict) || changed {
				t.Errorf("%s: changed=%t err=%v, want conflict", tc.name, changed, err)
			}
			continue
		}
		if err != nil || changed != tc.changed || got.State != tc.state {
			t.Errorf("%s: got=%+v changed=%t err=%v", tc.name, got, changed, err)
			continue
		}
		if changed && got.Revision != tc.plan.Revision+1 {
			t.Errorf("%s: revision = %d, want %d", tc.name, got.Revision, tc.plan.Revision+1)
		}
	}
}
