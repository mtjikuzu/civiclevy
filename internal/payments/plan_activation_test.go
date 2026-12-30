package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func approvePlanForActivation(t *testing.T, f *planServiceFixture) Plan {
	t.Helper()
	h := NewPlanHandler(f.svc)
	owner := planOwner()
	draft := createPlanThroughHTTP(t, h, owner, planCreateBody(10, true))
	return submitPlanThroughHTTP(t, h, owner, draft.Reference)
}

func planBookedBody(t *testing.T, reference string, references []string) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"schema_id": SchemaPlanBooked, "schema_version": 1,
		"plan_reference": reference, "instalment_liability_references": references,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func planRefusedBody(t *testing.T, reference, reason string) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"schema_id": accountingcontract.SchemaInstructionRefused, "schema_version": 1,
		"source": Source, "message": PlanActivatedAction,
		"reference": reference, "reason": reason,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func consumePlanAnswer(t *testing.T, f *planServiceFixture, event delivery.Event) {
	t.Helper()
	consumer := NewAnswerConsumer(f.st, f.clock, PlanAnswerHandlers(f.st, f.clock))
	if err := consumer.Consume(t.Context(), event); err != nil {
		t.Fatalf("consume plan answer %s: %v", event.ID, err)
	}
}

func planAnswerEvent(eventID, action, subject, body string) delivery.Event {
	return delivery.Event{
		ID: eventID, Source: accountingcontract.Source,
		Type: accountingcontract.EventType(action), Action: action,
		Subject: subject, Data: []byte(body),
	}
}

func planInstalmentReferences(count int) []string {
	out := make([]string, count)
	for index := range out {
		out[index] = fmt.Sprintf("LIAB-%d", index+1)
	}
	return out
}

func assertPlanActivationInstruction(t *testing.T, f *planServiceFixture, plan Plan) {
	t.Helper()
	var state, message string
	err := f.st.QueryRow(t.Context(), `SELECT state, message FROM payments.instruction
		WHERE reference = $1 AND source = $2`, plan.Reference, Source).Scan(&state, &message)
	if err != nil || state != InstructionStateSent || message != PlanActivatedAction {
		t.Fatalf("activation instruction = %q/%q, %v", state, message, err)
	}
	var raw []byte
	err = f.st.QueryRow(t.Context(), `SELECT data FROM payments.outbox
		WHERE subject = $1 AND event_type = $2`,
		plan.Reference, paymentcontract.TypePrefix+PlanActivatedAction).Scan(&raw)
	if err != nil {
		t.Fatalf("activation outbox event: %v", err)
	}
	var payload paymentcontract.PlanActivated
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode activation payload: %v", err)
	}
	if payload.SchemaID != SchemaPlanActivated || payload.SchemaVersion != 1 ||
		payload.PlanReference != plan.Reference || payload.AccountReference != plan.AccountReference ||
		len(payload.CoveredLiabilities) != len(plan.CoveredLiabilities) ||
		len(payload.Instalments) != len(plan.Schedule) {
		t.Fatalf("activation payload = %+v", payload)
	}
	for index, cover := range plan.CoveredLiabilities {
		got := payload.CoveredLiabilities[index]
		if got.LiabilityReference != cover.LiabilityReference || got.Amount != cover.Amount {
			t.Fatalf("activation cover %d = %+v, want %+v", index, got, cover)
		}
	}
	for index, item := range plan.Schedule {
		got := payload.Instalments[index]
		if got.Number != item.Number || got.DueDate != item.DueDate ||
			got.Capital != item.Capital || got.Interest != item.Interest {
			t.Fatalf("activation instalment %d = %+v, want %+v", index, got, item)
		}
	}
}

func assertPlanAnswerState(t *testing.T, st *Store, reference, state string) {
	t.Helper()
	var gotState, reason string
	err := st.QueryRow(t.Context(), `SELECT state, COALESCE(reason, '') FROM payments.instruction
		WHERE reference = $1 AND message = $2`, reference, PlanActivatedAction).Scan(&gotState, &reason)
	if err != nil || gotState != state {
		t.Fatalf("activation instruction answer = %q/%q, %v", gotState, reason, err)
	}
}

func TestPlanApprovalSendsActivationAndBookedActivates(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	activating := approvePlanForActivation(t, f)
	if activating.State != PlanStateActivating || activating.Revision != 3 {
		t.Fatalf("activating plan = %+v", activating)
	}
	assertPlanActivationInstruction(t, f, activating)
	references := planInstalmentReferences(len(activating.Schedule))
	consumePlanAnswer(t, f, planAnswerEvent(planActivationEventID, PlanBookedAction,
		activating.Reference, planBookedBody(t, activating.Reference, references)))
	active, err := f.svc.Get(t.Context(), planOwner(), "req", activating.Reference)
	if err != nil {
		t.Fatal(err)
	}
	if active.State != PlanStateActive || active.Revision != 4 ||
		len(active.InstalmentLiabilityReferences) != len(references) {
		t.Fatalf("active plan = %+v", active)
	}
	for index, reference := range references {
		if active.InstalmentLiabilityReferences[index] != reference {
			t.Fatalf("instalment references = %v", active.InstalmentLiabilityReferences)
		}
	}
	assertPlanAnswerState(t, f.st, activating.Reference, InstructionStateAnswered)
}

func TestPlanBookedRedeliveryChangesNothing(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	activating := approvePlanForActivation(t, f)
	references := planInstalmentReferences(len(activating.Schedule))
	body := planBookedBody(t, activating.Reference, references)
	consumePlanAnswer(t, f, planAnswerEvent(planActivationEventID, PlanBookedAction,
		activating.Reference, body))
	before, err := f.svc.Get(t.Context(), planOwner(), "req", activating.Reference)
	if err != nil {
		t.Fatal(err)
	}
	beforeCounts := loadPlanActivationCounts(t, f.st, activating.Reference)
	consumePlanAnswer(t, f, planAnswerEvent("evt-plan-booked-again", PlanBookedAction,
		activating.Reference, body))
	after, err := f.svc.Get(t.Context(), planOwner(), "req", activating.Reference)
	if err != nil {
		t.Fatal(err)
	}
	if after.State != PlanStateActive || after.Revision != before.Revision ||
		len(after.InstalmentLiabilityReferences) != len(references) {
		t.Fatalf("redelivered plan = %+v", after)
	}
	if got := loadPlanActivationCounts(t, f.st, activating.Reference); got != beforeCounts {
		t.Fatalf("redelivery counts = %+v, want %+v", got, beforeCounts)
	}
}

type planActivationParameterCounts struct {
	history, instructionRevision, outbox int
}

func loadPlanActivationCounts(t *testing.T, st *Store, reference string) planActivationParameterCounts {
	t.Helper()
	var counts planActivationParameterCounts
	err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM core.history_record WHERE target_kind = 'plan' AND target = $1),
		(SELECT revision FROM payments.instruction WHERE reference = $1 AND message = $2),
		(SELECT count(*) FROM payments.outbox WHERE subject = $1)`,
		reference, PlanActivatedAction).Scan(&counts.history, &counts.instructionRevision, &counts.outbox)
	if err != nil {
		t.Fatal(err)
	}
	return counts
}

func TestPlanActivationRefusalReturnsDraftWithReason(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	activating := approvePlanForActivation(t, f)
	consumePlanAnswer(t, f, planAnswerEvent("evt-plan-refused", accountingcontract.ActionInstructionRefused,
		activating.Reference, planRefusedBody(t, activating.Reference, "plan_cover_changed")))
	draft, err := f.svc.Get(t.Context(), planOwner(), "req", activating.Reference)
	if err != nil {
		t.Fatal(err)
	}
	if draft.State != PlanStateDraft || draft.RefusalReason != "plan_cover_changed" ||
		draft.Revision != 4 || draft.ApprovedBySystem || draft.DecidedBy != "" ||
		len(draft.InstalmentLiabilityReferences) != 0 {
		t.Fatalf("refused draft = %+v", draft)
	}
	assertPlanAnswerState(t, f.st, activating.Reference, InstructionStateRefused)
	var reason string
	err = f.st.QueryRow(t.Context(), `SELECT COALESCE(reason, '') FROM payments.instruction
		WHERE reference = $1 AND message = $2`, activating.Reference, PlanActivatedAction).Scan(&reason)
	if err != nil || reason != "plan_cover_changed" {
		t.Fatalf("instruction refusal reason = %q, %v", reason, err)
	}
	var historyReason string
	err = f.st.QueryRow(t.Context(), `SELECT COALESCE(reason, '') FROM core.history_record
		WHERE target_kind = 'plan' AND target = $1 AND action = $2`,
		activating.Reference, planActionFailed).Scan(&historyReason)
	if err != nil || historyReason != "plan_cover_changed" {
		t.Fatalf("refusal history reason = %q, %v", historyReason, err)
	}
}

func TestPlanActivationAnswerLeavesOtherPlansAlone(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	h := NewPlanHandler(f.svc)
	owner := planOwner()
	draft := createPlanThroughHTTP(t, h, owner, planCreateBody(10, true))
	consumePlanAnswer(t, f, planAnswerEvent("evt-plan-unknown", PlanBookedAction,
		"plan-missing", planBookedBody(t, "plan-missing", []string{"LIAB-1"})))
	loaded, err := f.svc.Get(t.Context(), owner, "req", draft.Reference)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.State != PlanStateDraft || loaded.Revision != draft.Revision {
		t.Fatalf("draft changed = %+v", loaded)
	}
}

func callPlanAnswerHandler(ctx context.Context, t *testing.T, f *planServiceFixture,
	answer InstructionAnswer,
) error {
	t.Helper()
	handler := PlanAnswerHandlers(f.st, f.clock)[PlanActivatedAction]
	txCtx := context.WithoutCancel(ctx)
	return f.st.WithTx(txCtx, func(_ context.Context, tx pgx.Tx) error {
		return handler(ctx, tx, answer)
	})
}

func TestPlanActivationAnswerHandlesMissingPlanAndBadReferences(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	if err := callPlanAnswerHandler(t.Context(), t, f, InstructionAnswer{
		Reference: "plan-missing", Outcome: InstructionStateAnswered,
	}); err != nil {
		t.Fatalf("missing plan answer = %v", err)
	}
	activating := approvePlanForActivation(t, f)
	partial := InstructionAnswer{Reference: activating.Reference,
		Outcome: InstructionStateAnswered, InstalmentLiabilityReferences: []string{"LIAB-1"}}
	if err := callPlanAnswerHandler(t.Context(), t, f, partial); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("partial references = %v", err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := callPlanAnswerHandler(canceled, t, f, partial); err == nil {
		t.Fatal("canceled answer was accepted")
	}
	unchanged, err := f.svc.Get(t.Context(), planOwner(), "req", activating.Reference)
	if err != nil || unchanged.State != PlanStateActivating || unchanged.Revision != activating.Revision {
		t.Fatalf("plan changed = %+v, %v", unchanged, err)
	}
}
