package payments

import (
	"errors"
	"slices"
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

type activationExpectation struct {
	state     string
	reason    string
	refs      []string
	changed   bool
	err       error
	approved  bool
	decidedBy domain.PrincipalID
}

func assertActivationPlan(t *testing.T, before Plan, answer InstructionAnswer,
	want activationExpectation,
) {
	t.Helper()
	after, changed, err := planApplyActivationAnswer(before, answer)
	if changed != want.changed {
		t.Fatalf("changed = %t, want %t; after=%+v", changed, want.changed, after)
	}
	if !errors.Is(err, want.err) {
		t.Fatalf("err = %v, want %v", err, want.err)
	}
	if !want.changed {
		assertActivationUnchanged(t, before, after)
		return
	}
	assertActivationFields(t, before, after, want)
}

func assertActivationUnchanged(t *testing.T, before, after Plan) {
	t.Helper()
	if after.Revision != before.Revision {
		t.Fatalf("revision = %d, want %d", after.Revision, before.Revision)
	}
	if after.State != before.State {
		t.Fatalf("state = %q, want %q", after.State, before.State)
	}
	if after.RefusalReason != before.RefusalReason {
		t.Fatalf("refusal reason = %q, want %q", after.RefusalReason, before.RefusalReason)
	}
}

func assertActivationFields(t *testing.T, before, after Plan, want activationExpectation) {
	t.Helper()
	if after.State != want.state || after.RefusalReason != want.reason {
		t.Fatalf("after = %+v, want %+v", after, want)
	}
	if after.Revision != before.Revision+1 {
		t.Fatalf("revision = %d, want %d", after.Revision, before.Revision+1)
	}
	if after.ApprovedBySystem != want.approved || after.DecidedBy != want.decidedBy {
		t.Fatalf("approval = %+v, want %+v", after, want)
	}
	if !slices.Equal(after.InstalmentLiabilityReferences, want.refs) {
		t.Fatalf("references = %v, want %v", after.InstalmentLiabilityReferences, want.refs)
	}
}

func TestPlanApplyActivationAnswerBooksAndRefuses(t *testing.T) {
	t.Parallel()
	answered := InstructionAnswer{
		Reference: planActivationSubject, Outcome: InstructionStateAnswered,
		InstalmentLiabilityReferences: []string{"LIAB-1", "LIAB-2"},
	}
	assertActivationPlan(t, activatablePlan(), answered, activationExpectation{
		state: PlanStateActive, refs: answered.InstalmentLiabilityReferences,
		changed: true, approved: true,
	})
	refused := InstructionAnswer{Reference: planActivationSubject,
		Outcome: InstructionStateRefused, Reason: " plan_cover_changed "}
	assertActivationPlan(t, activatablePlan(), refused, activationExpectation{
		state: PlanStateDraft, reason: "plan_cover_changed", changed: true,
	})
}

func TestPlanApplyActivationAnswerRejectsBadAnswers(t *testing.T) {
	t.Parallel()
	answered := func(references ...string) InstructionAnswer {
		return InstructionAnswer{Reference: planActivationSubject,
			Outcome: InstructionStateAnswered, InstalmentLiabilityReferences: references}
	}
	for _, tc := range []struct {
		name   string
		answer InstructionAnswer
		want   error
	}{
		{"fewer references", answered("LIAB-1"), domain.ErrMalformedPayload},
		{"repeated references", answered("LIAB-1", "LIAB-1"), domain.ErrMalformedPayload},
		{"blank reference", answered("LIAB-1", " "), domain.ErrMalformedPayload},
		{"no reason", InstructionAnswer{Reference: planActivationSubject,
			Outcome: InstructionStateRefused, Reason: " "}, domain.ErrMalformedPayload},
		{"unknown outcome", InstructionAnswer{Reference: planActivationSubject,
			Outcome: "unknown"}, domain.ErrMalformedPayload},
		{"wrong plan", InstructionAnswer{Reference: "other-plan",
			Outcome: InstructionStateAnswered}, domain.ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertActivationPlan(t, activatablePlan(), tc.answer, activationExpectation{
				err: tc.want,
			})
		})
	}
}

func TestPlanApplyActivationAnswerIgnoresOtherStates(t *testing.T) {
	t.Parallel()
	answer := InstructionAnswer{
		Reference: planActivationSubject, Outcome: InstructionStateAnswered,
		InstalmentLiabilityReferences: []string{"LIAB-1", "LIAB-2"},
	}
	for _, state := range []string{PlanStateActive, PlanStateDraft, PlanStateApproved} {
		before := activatablePlan()
		before.State = state
		assertActivationPlan(t, before, answer, activationExpectation{})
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
		for _, action := range []string{PlanActivatedAction, PlanSettledAction, PlanUnwoundAction} {
			handler := PlanAnswerHandlers(tc.store, tc.clock)[action]
			if err := handler(t.Context(), nil, InstructionAnswer{}); !errors.Is(err, domain.ErrUnavailable) {
				t.Fatalf("%s %s handler = %v", tc.name, action, err)
			}
		}
	}
}
