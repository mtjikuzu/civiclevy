package payments

import (
	"encoding/json"
	"testing"
)

func consumePlanSettled(t *testing.T, f *planServiceFixture, eventID, reference string) {
	t.Helper()
	consumePlanAnswer(t, f, planAnswerEvent(eventID, PlanSettledAction, reference,
		planSettledEventBody(t, reference, "JRN-SETTLED")))
}

func TestPlanSettledCompletesPlanOnce(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	h := NewPlanHandler(f.svc)
	owner := planOwner()

	fromActive := createPlanThroughHTTP(t, h, owner, planCreateBody(10, true))
	submitPlanThroughHTTP(t, h, owner, fromActive.Reference)
	activate := func(plan Plan) Plan {
		t.Helper()
		refs := planInstalmentReferences(len(plan.Schedule))
		consumePlanAnswer(t, f, planAnswerEvent(planActivationEventID, PlanBookedAction,
			plan.Reference, planBookedBody(t, plan.Reference, refs)))
		active, err := f.svc.Get(t.Context(), owner, "req", plan.Reference)
		if err != nil {
			t.Fatal(err)
		}
		return active
	}
	fromActive = activate(fromActive)
	fromGraceDraft := createPlanThroughHTTP(t, h, owner, planCreateBody(10, true))
	submitPlanThroughHTTP(t, h, owner, fromGraceDraft.Reference)
	fromGrace := activate(fromGraceDraft)
	if _, err := f.st.Exec(t.Context(), `UPDATE payments.plan SET state=$2 WHERE reference=$1`,
		fromGrace.Reference, PlanStateInGrace); err != nil {
		t.Fatal(err)
	}
	fromGrace, err := f.svc.Get(t.Context(), owner, "req", fromGrace.Reference)
	if err != nil || fromGrace.State != PlanStateInGrace {
		t.Fatalf("in grace plan = %+v, %v", fromGrace, err)
	}

	for _, plan := range []Plan{fromActive, fromGrace} {
		beforeState := plan.State
		consumePlanSettled(t, f, "evt-settle-"+plan.Reference, plan.Reference)
		completed, err := f.svc.Get(t.Context(), owner, "req", plan.Reference)
		if err != nil {
			t.Fatal(err)
		}
		if completed.State != PlanStateCompleted || completed.Revision != plan.Revision+1 ||
			planOutboxCount(t, f.st, PlanCompletedType, plan.Reference) != 1 {
			t.Fatalf("completed plan = %+v", completed)
		}
		assertPlanCompletedEvent(t, f, plan.Reference)
		assertPlanCompletionHistory(t, f, plan.Reference, beforeState)
		consumePlanSettled(t, f, "evt-settle-again-"+plan.Reference, plan.Reference)
		again, err := f.svc.Get(t.Context(), owner, "req", plan.Reference)
		if err != nil || again.State != PlanStateCompleted || again.Revision != completed.Revision ||
			planOutboxCount(t, f.st, PlanCompletedType, plan.Reference) != 1 {
			t.Fatalf("redelivered completed plan = %+v, %v", again, err)
		}
		if count := planCompletionHistoryCount(t, f, plan.Reference); count != 1 {
			t.Fatalf("completion history rows = %d", count)
		}
	}
}

func assertPlanCompletedEvent(t *testing.T, f *planServiceFixture, reference string) {
	t.Helper()
	var event struct {
		SchemaID              string `json:"schema_id"`
		SchemaVersion         int    `json:"schema_version"`
		Reference             string `json:"reference"`
		AccountReference      string `json:"account_reference"`
		RegistrationReference string `json:"registration_reference"`
		TaxpayerReference     string `json:"taxpayer_reference"`
		TaxType               string `json:"tax_type"`
		Currency              string `json:"currency"`
	}
	var raw []byte
	err := f.st.QueryRow(t.Context(), `SELECT data FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`, PlanCompletedType, reference).Scan(&raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatal(err)
	}
	if event.SchemaID != SchemaPlanCompleted || event.SchemaVersion != 1 ||
		event.Reference != reference || event.TaxpayerReference != "TP-1" ||
		event.AccountReference == "" || event.RegistrationReference == "" ||
		event.TaxType == "" || event.Currency == "" {
		t.Fatalf("plan_completed data = %+v", event)
	}
}

func assertPlanCompletionHistory(t *testing.T, f *planServiceFixture, reference, previousState string) {
	t.Helper()
	var previous, next string
	err := f.st.QueryRow(t.Context(), `SELECT previous_state, next_state FROM core.history_record
		WHERE target_kind='plan' AND target=$1 AND action=$2`, reference, planActionCompleted).
		Scan(&previous, &next)
	if err != nil || previous != previousState || next != PlanStateCompleted {
		t.Fatalf("completion history = %q -> %q, %v", previous, next, err)
	}
}

func planCompletionHistoryCount(t *testing.T, f *planServiceFixture, reference string) int {
	t.Helper()
	var count int
	if err := f.st.QueryRow(t.Context(), `SELECT count(*) FROM core.history_record
		WHERE target_kind='plan' AND target=$1 AND action=$2`,
		reference, planActionCompleted).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestPlanSettlementLeavesUnknownAndUnfinishedPlansAlone(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	h := NewPlanHandler(f.svc)
	owner := planOwner()
	draft := createPlanThroughHTTP(t, h, owner, planCreateBody(10, true))
	consumePlanSettled(t, f, "evt-missing", "plan-missing")
	consumePlanSettled(t, f, "evt-draft", draft.Reference)
	loaded, err := f.svc.Get(t.Context(), owner, "req", draft.Reference)
	if err != nil || loaded.State != PlanStateDraft || loaded.Revision != draft.Revision {
		t.Fatalf("draft after settlement = %+v, %v", loaded, err)
	}
	if planOutboxCount(t, f.st, PlanCompletedType, draft.Reference) != 0 {
		t.Fatal("draft settlement published plan_completed")
	}
}
