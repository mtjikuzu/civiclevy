package payments

import (
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	planActivationEventID = "evt-plan-booked"
	planActivationSubject = "plan-1"
)

func planBookedTestEvent(body string) delivery.Event {
	return delivery.Event{
		ID: planActivationEventID, Source: accountingcontract.Source,
		Type:   accountingcontract.EventType(PlanBookedAction),
		Action: PlanBookedAction, Subject: planActivationSubject, Data: []byte(body),
	}
}

func TestDecodePlanBookedRequiresCompleteEvidence(t *testing.T) {
	t.Parallel()
	valid := `{"schema_id":"PlanBooked","schema_version":1,"plan_reference":"plan-1",` +
		`"instalment_liability_references":["LIAB-1","LIAB-2"]}`
	for _, tc := range []struct {
		name string
		body string
		want error
	}{
		{"valid", valid, nil},
		{"missing references", `{"schema_id":"PlanBooked","schema_version":1,"plan_reference":"plan-1"}`, domain.ErrMalformedPayload},
		{"blank reference", `{"schema_id":"PlanBooked","schema_version":1,"plan_reference":"plan-1",` +
			`"instalment_liability_references":["LIAB-1",""]}`, domain.ErrMalformedPayload},
		{"repeated reference", `{"schema_id":"PlanBooked","schema_version":1,"plan_reference":"plan-1",` +
			`"instalment_liability_references":["LIAB-1","LIAB-1"]}`, domain.ErrMalformedPayload},
		{"blank plan", `{"schema_id":"PlanBooked","schema_version":1,"plan_reference":"",` +
			`"instalment_liability_references":["LIAB-1"]}`, domain.ErrMalformedPayload},
		{"wrong schema", `{"schema_id":"PlanActivated","schema_version":1,"plan_reference":"plan-1",` +
			`"instalment_liability_references":["LIAB-1"]}`, domain.ErrMalformedPayload},
		{"unknown version", `{"schema_id":"PlanBooked","schema_version":2}`, domain.ErrUnknownVersion},
		{"malformed json", "{", domain.ErrMalformedPayload},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			answer, keep, err := decodeInstructionAnswer(planBookedTestEvent(tc.body))
			if !errors.Is(err, tc.want) || keep != (tc.want == nil) {
				t.Fatalf("decode = %+v, keep=%t, err=%v; want %v", answer, keep, err, tc.want)
			}
			if tc.want == nil && (answer.Message != PlanActivatedAction ||
				answer.Outcome != InstructionStateAnswered || answer.Reference != planActivationSubject ||
				len(answer.InstalmentLiabilityReferences) != 2 ||
				answer.InstalmentLiabilityReferences[1] != "LIAB-2") {
				t.Fatalf("answer = %+v", answer)
			}
		})
	}
	mismatch := planBookedTestEvent(valid)
	mismatch.Subject = "other-plan"
	if _, keep, err := decodeInstructionAnswer(mismatch); keep || !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("subject mismatch = keep=%t err=%v", keep, err)
	}
}

func activatablePlan() Plan {
	return Plan{
		Reference: planActivationSubject, State: PlanStateActivating,
		ApprovedBySystem: true, Revision: 7, Schedule: []PlanInstalment{{Number: 1}, {Number: 2}},
	}
}

func TestPlanApplyActivationAnswerMovesOnlyActivatingPlans(t *testing.T) {
	t.Parallel()
	answered := InstructionAnswer{
		Reference: planActivationSubject, Outcome: InstructionStateAnswered,
		InstalmentLiabilityReferences: []string{"LIAB-1", "LIAB-2"},
	}
	refused := InstructionAnswer{Reference: planActivationSubject,
		Outcome: InstructionStateRefused, Reason: " plan_cover_changed "}
	for _, tc := range []struct {
		name            string
		plan            Plan
		answer          InstructionAnswer
		state           string
		refusal         string
		references      []string
		changed         bool
		want            error
		clearedApproval bool
	}{
		{"booked", activatablePlan(), answered, PlanStateActive, "", answered.InstalmentLiabilityReferences, true, nil, false},
		{"refused", activatablePlan(), refused, PlanStateDraft, "plan_cover_changed", nil, true, nil, true},
		{"fewer references", activatablePlan(), InstructionAnswer{
			Reference: planActivationSubject, Outcome: InstructionStateAnswered,
			InstalmentLiabilityReferences: []string{"LIAB-1"}}, "", "", nil, false, domain.ErrMalformedPayload, false},
		{"repeated references", activatablePlan(), InstructionAnswer{
			Reference: planActivationSubject, Outcome: InstructionStateAnswered,
			InstalmentLiabilityReferences: []string{"LIAB-1", "LIAB-1"}}, "", "", nil, false, domain.ErrMalformedPayload, false},
		{"blank reference", activatablePlan(), InstructionAnswer{
			Reference: planActivationSubject, Outcome: InstructionStateAnswered,
			InstalmentLiabilityReferences: []string{"LIAB-1", " "}}, "", "", nil, false, domain.ErrMalformedPayload, false},
		{"no reason", activatablePlan(), InstructionAnswer{Reference: planActivationSubject,
			Outcome: InstructionStateRefused, Reason: " "}, "", "", nil, false, domain.ErrMalformedPayload, false},
		{"unknown outcome", activatablePlan(), InstructionAnswer{Reference: planActivationSubject,
			Outcome: "unknown"}, "", "", nil, false, domain.ErrMalformedPayload, false},
		{"wrong plan", activatablePlan(), InstructionAnswer{Reference: "other-plan",
			Outcome: InstructionStateAnswered}, "", "", nil, false, domain.ErrConflict, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			before := tc.plan
			after, changed, err := planApplyActivationAnswer(tc.plan, tc.answer)
			if !errors.Is(err, tc.want) || changed != tc.changed {
				t.Fatalf("apply = %+v, changed=%t, err=%v", after, changed, err)
			}
			if !tc.changed {
				if after.Revision != before.Revision || after.State != before.State || after.RefusalReason != before.RefusalReason {
					t.Fatalf("unchanged plan moved: %+v", after)
				}
				return
			}
			if after.State != tc.state || after.RefusalReason != tc.refusal ||
				len(after.InstalmentLiabilityReferences) != len(tc.references) ||
				after.Revision != before.Revision+1 {
				t.Fatalf("after = %+v", after)
			}
			for i, ref := range tc.references {
				if after.InstalmentLiabilityReferences[i] != ref {
					t.Fatalf("references = %v", after.InstalmentLiabilityReferences)
				}
			}
			if tc.clearedApproval && (after.ApprovedBySystem || after.DecidedBy != "") {
				t.Fatalf("refused draft kept approval: %+v", after)
			}
		})
	}
	for _, state := range []string{PlanStateActive, PlanStateDraft, PlanStateApproved} {
		plan := activatablePlan()
		plan.State = state
		after, changed, err := planApplyActivationAnswer(plan, answered)
		if err != nil || changed || after.State != state || after.Revision != plan.Revision {
			t.Fatalf("state %s changed: %+v, %t, %v", state, after, changed, err)
		}
	}
}

func TestPlanLiabilityReferencesValidChecksList(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		refs []string
		want bool
	}{
		{"valid", []string{"LIAB-1", "LIAB-2"}, true},
		{"empty", nil, false},
		{"blank", []string{"LIAB-1", " "}, false},
		{"repeated", []string{"LIAB-1", "LIAB-1"}, false},
	} {
		if got := planLiabilityReferencesValid(tc.refs); got != tc.want {
			t.Errorf("%s = %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestPlanAnswerHandlersRequireStoreAndClock(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(historyInstant)
	for _, tc := range []struct {
		name  string
		store *Store
		clock clock.Clock
	}{
		{"no store", nil, c},
		{"no clock", &Store{}, nil},
	} {
		handler := PlanAnswerHandlers(tc.store, tc.clock)[PlanActivatedAction]
		if err := handler(t.Context(), nil, InstructionAnswer{}); !errors.Is(err, domain.ErrUnavailable) {
			t.Fatalf("%s handler = %v", tc.name, err)
		}
	}
}
