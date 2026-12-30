package payments

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestDecidePlanWatchEntersGraceThenTerminates(t *testing.T) {
	t.Parallel()
	unpaid := []planWatchInstalment{watchItem(1, "2027-01-01", false, "")}
	cases := []struct {
		name      string
		items     []planWatchInstalment
		day       string
		graceDays int
		wantState string
		wantDue   bool
	}{
		{"inside grace", unpaid, "2027-01-14", 14, PlanStateInGrace, false},
		{"on grace boundary", unpaid, "2027-01-15", 14, PlanStateInGrace, false},
		{"after grace", unpaid, "2027-01-16", 14, PlanStateTerminating, true},
		{"zero grace first overdue day", unpaid, "2027-01-02", 0, PlanStateTerminating, true},
		{"settled late stays in grace",
			[]planWatchInstalment{watchItem(1, "2027-01-01", true, "2027-01-16")},
			"2027-01-16", 14, PlanStateInGrace, false},
		{"settled inside grace clears",
			[]planWatchInstalment{watchItem(1, "2027-01-01", true, "2027-01-10")},
			"2027-01-16", 14, PlanStateActive, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := decidePlanWatch(PlanStateInGrace, tc.items, tc.day, tc.graceDays, 7)
			if err != nil || got.NextState != tc.wantState {
				t.Fatalf("decision = %+v, %v; want state %s", got, err, tc.wantState)
			}
			if (got.Overdue != nil) != tc.wantDue {
				t.Fatalf("overdue = %+v, want present=%t", got.Overdue, tc.wantDue)
			}
			if got.Overdue != nil && got.Overdue.Number != 1 {
				t.Fatalf("overdue instalment = %+v, want 1", got.Overdue)
			}
		})
	}
}

func TestDecidePlanWatchTerminatingReturnsActiveWhenArrearsClear(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		items []planWatchInstalment
		want  string
	}{
		{"settled overdue clears", []planWatchInstalment{watchItem(1, "2027-01-01", true, "2027-01-10")},
			PlanStateActive},
		{"unsettled overdue stays", []planWatchInstalment{watchItem(1, "2027-01-01", false, "")},
			PlanStateTerminating},
		{"future instalment does not block", []planWatchInstalment{watchItem(2, "2027-02-01", false, "")},
			PlanStateActive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := decidePlanWatch(PlanStateTerminating, tc.items, "2027-01-16", 14, 7)
			if err != nil || got.NextState != tc.want {
				t.Fatalf("terminating decision = %+v, %v; want %s", got, err, tc.want)
			}
		})
	}
}

func TestPlanWatchTransitionActionNamesTerminationMoves(t *testing.T) {
	t.Parallel()
	cases := []struct {
		from, to, want string
	}{
		{PlanStateActive, PlanStateInGrace, planActionInGrace},
		{PlanStateInGrace, PlanStateActive, planActionGraceCleared},
		{PlanStateInGrace, PlanStateTerminating, planActionTerminating},
		{PlanStateTerminating, PlanStateActive, planActionTerminationCancelled},
		{PlanStateActive, PlanStateActive, ""},
	}
	for _, tc := range cases {
		if got := planWatchTransitionAction(tc.from, tc.to); got != tc.want {
			t.Errorf("action(%s -> %s) = %q, want %q", tc.from, tc.to, got, tc.want)
		}
	}
}

func TestPlanStateTransitionAllowsTerminatingMoves(t *testing.T) {
	t.Parallel()
	cases := []struct {
		state, action, want string
		ok                  bool
	}{
		{PlanStateActive, planActionTerminating, PlanStateTerminating, true},
		{PlanStateInGrace, planActionTerminating, PlanStateTerminating, true},
		{PlanStateDraft, planActionTerminating, "", false},
		{PlanStateTerminating, planActionTerminationCancelled, PlanStateActive, true},
		{PlanStateTerminating, planActionTerminated, PlanStateTerminated, true},
		{PlanStateActive, planActionTerminated, "", false},
	}
	for _, tc := range cases {
		got, err := planStateTransition(tc.state, tc.action)
		if tc.ok && (err != nil || got != tc.want) {
			t.Errorf("%s/%s = %q, %v; want %q", tc.state, tc.action, got, err, tc.want)
		}
		if !tc.ok && err == nil {
			t.Errorf("%s/%s accepted", tc.state, tc.action)
		}
	}
}

func TestPlanTerminationPenaltyUsesPackPolicy(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	day := "2027-01-16"
	got, err := planTerminationPenalty(pack, day, 800000)
	if err != nil || got == nil || *got != "200.00" {
		t.Fatalf("fixed penalty = %v, %v; want 200.00", got, err)
	}
	if got, err := planTerminationPenalty(pack, day, 0); err != nil || got == nil {
		t.Fatalf("fixed penalty on zero capital = %v, %v", got, err)
	}
	percentage := *pack
	percentage.Accounting.Penalties = append([]countrypack.PenaltyPolicy(nil),
		pack.Accounting.Penalties...)
	percentage.Payments.Plans.TerminationPenalty = domain.PercentOfTax
	for index := range percentage.Accounting.Penalties {
		if percentage.Accounting.Penalties[index].Kind != planTerminationPenaltyKind {
			continue
		}
		policy := &percentage.Accounting.Penalties[index]
		policy.Formula = domain.PercentOfTax
		policy.CapAmount = "300.00"
		rate, rateErr := domain.ParseDecimal("0.05", 2)
		if rateErr != nil {
			t.Fatal(rateErr)
		}
		policy.Rates[0].Value = rate
	}
	got, err = planTerminationPenalty(&percentage, day, 800000)
	if err != nil || got == nil || *got != "300.00" {
		t.Fatalf("capped percent penalty = %v, %v; want 300.00", got, err)
	}
}

func TestPlanTerminationPenaltyRejectsInvalidPolicyAndInput(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	if _, err := planTerminationPenalty(nil, "2027-01-16", 100); err == nil {
		t.Fatal("nil pack accepted")
	}
	if _, err := planTerminationPenalty(pack, "2027-01-16", -1); err == nil {
		t.Fatal("negative capital accepted")
	}
	if _, err := planTerminationPenalty(pack, "2025-12-31", 100); err == nil {
		t.Fatal("day before the rate table accepted")
	}
	zero := *pack
	zero.Accounting.Penalties = append([]countrypack.PenaltyPolicy(nil), pack.Accounting.Penalties...)
	for index := range zero.Accounting.Penalties {
		if zero.Accounting.Penalties[index].Kind != planTerminationPenaltyKind {
			continue
		}
		rate, rateErr := domain.ParseDecimal("0.00", 2)
		if rateErr != nil {
			t.Fatal(rateErr)
		}
		zero.Accounting.Penalties[index].Rates[0].Value = rate
	}
	if got, err := planTerminationPenalty(&zero, "2027-01-16", 100); err != nil || got != nil {
		t.Fatalf("zero penalty = %v, %v; want none", got, err)
	}
	noPolicy := *pack
	noPolicy.Accounting.Penalties = nil
	if got, err := planTerminationPenalty(&noPolicy, "2027-01-16", 100); err != nil || got != nil {
		t.Fatalf("missing policy = %v, %v; want none", got, err)
	}
	mismatch := *pack
	mismatch.Accounting.Penalties = append([]countrypack.PenaltyPolicy(nil),
		pack.Accounting.Penalties...)
	mismatch.Payments.Plans.TerminationPenalty = domain.PercentOfTax
	if _, err := planTerminationPenalty(&mismatch, "2027-01-16", 100); err == nil {
		t.Fatal("mismatched formula accepted")
	}
	rate, err := domain.ParseDecimal("0.05", 2)
	if err != nil {
		t.Fatal(err)
	}
	policy := countrypack.PenaltyPolicy{Kind: planTerminationPenaltyKind}
	policy.Formula = "unknown"
	if _, err := planTerminationPenaltyTotal(policy, rate, 100, 2); err == nil {
		t.Fatal("unknown penalty formula accepted")
	}
	if _, err := planTerminationPenaltyTotal(policy, domain.Decimal{}, 100, 2); err == nil {
		t.Fatal("invalid penalty rate accepted")
	}
	policy.Formula = domain.Fixed
	policy.CapAmount = "bad"
	if _, err := planTerminationPenaltyTotal(policy, rate, 100, 2); err == nil {
		t.Fatal("malformed cap amount accepted")
	}
	policy.CapAmount = ""
	policy.CapRatio = "bad"
	if _, err := planTerminationPenaltyLimit(policy, 100, 2); err == nil {
		t.Fatal("malformed cap ratio accepted")
	}
	unknown := *pack
	unknown.Payments.Plans.DefaultAction = "waive"
	if err := (PlanWatch{Pack: &unknown}).prepareDefaultReview(t.Context(), nil,
		&storedPlanTermination{}, Plan{}, time.Time{}); err == nil {
		t.Fatal("unknown default action accepted")
	}
}

func TestPlanApplyUnwoundAnswerMarksTerminatedPlan(t *testing.T) {
	t.Parallel()
	base := Plan{Reference: "plan-1", State: PlanStateTerminating, Currency: "example", Revision: 3}
	cases := []struct {
		name        string
		plan        Plan
		answer      InstructionAnswer
		wantState   string
		wantChanged bool
	}{
		{"terminating", base, InstructionAnswer{Reference: "plan-1", AcceleratedAmount: "8000.00"},
			PlanStateTerminated, true},
		{"active", Plan{Reference: "plan-1", State: PlanStateActive, Currency: "example"},
			InstructionAnswer{Reference: "plan-1", AcceleratedAmount: "8000.00"},
			PlanStateActive, false},
		{"already terminated", Plan{Reference: "plan-1", State: PlanStateTerminated, Currency: "example"},
			InstructionAnswer{Reference: "plan-1", AcceleratedAmount: "8000.00"},
			PlanStateTerminated, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, changed, err := planApplyUnwoundAnswer(tc.plan, tc.answer, 2)
			if err != nil || changed != tc.wantChanged || got.State != tc.wantState {
				t.Fatalf("got=%+v changed=%t err=%v; want state %s", got, changed, err, tc.wantState)
			}
			if changed && (got.AcceleratedAmount != "8000.00" || got.Revision != tc.plan.Revision+1) {
				t.Fatalf("unwound plan = %+v", got)
			}
		})
	}
}

func TestPlanApplyUnwoundAnswerRejectsConflictsAndMalformedAmounts(t *testing.T) {
	t.Parallel()
	base := Plan{Reference: "plan-1", State: PlanStateTerminating, Currency: "example", Revision: 3}
	cases := []struct {
		name   string
		plan   Plan
		answer InstructionAnswer
		want   error
	}{
		{"other plan", base, InstructionAnswer{Reference: "plan-2", AcceleratedAmount: "8000.00"},
			domain.ErrConflict},
		{"missing amount", base, InstructionAnswer{Reference: "plan-1"}, domain.ErrMalformedPayload},
		{"bad scale", base, InstructionAnswer{Reference: "plan-1", AcceleratedAmount: "8000.001"},
			domain.ErrMalformedPayload},
		{"missing currency", Plan{Reference: "plan-1", State: PlanStateTerminating, Revision: 3},
			InstructionAnswer{Reference: "plan-1", AcceleratedAmount: "8000.00"},
			domain.ErrMalformedPayload},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, changed, err := planApplyUnwoundAnswer(tc.plan, tc.answer, 2)
			if !errors.Is(err, tc.want) || changed {
				t.Fatalf("changed=%t err=%v; want %v", changed, err, tc.want)
			}
		})
	}
}

func planUnwoundEventBody(t *testing.T, reference, journal, amount string) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"schema_id": SchemaPlanUnwound, "schema_version": 1,
		"plan_reference": reference, "journal_reference": journal,
		"accelerated_amount": amount,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestPlanTerminationServiceUnavailableAndHelpers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	if _, err := (&PlanService{}).ProposeTermination(ctx, auth.Principal{}, "req", "plan-1",
		PlanTerminationRequest{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unavailable propose = %v", err)
	}
	if _, err := (&PlanService{}).DecideTermination(ctx, auth.Principal{}, "req", "plan-1",
		PlanTerminationDecisionRequest{Decision: PlanDecisionApprove}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unavailable decide = %v", err)
	}
	if err := planTerminationIssue(PlanTerminationDecisionRequest{Decision: "unknown"}); err == nil {
		t.Fatal("unknown termination decision accepted")
	}
	items := []planWatchInstalment{
		watchItem(1, "2027-01-01", true, "2027-01-10"),
		watchItem(2, "2027-02-01", false, ""),
	}
	if got := planUnpaidCapitalMinor(items); got != 10000 {
		t.Fatalf("unpaid capital = %d, want 10000", got)
	}
	if _, err := planTerminationArrearsClear(items, "bad"); err == nil {
		t.Fatal("invalid arrears day accepted")
	}
	if _, _, err := planGraceExpired(items, "bad", 14); err == nil {
		t.Fatal("invalid grace expiry day accepted")
	}
	invalid := []planWatchInstalment{watchItem(1, "bad", false, "")}
	if _, _, err := planGraceExpired(invalid, "2027-01-16", 14); err == nil {
		t.Fatal("invalid due day accepted for grace expiry")
	}
	pack, _ := planTestPack(t)
	now := watchDay(t, watchBaseDay)
	badTimezone := *pack
	badTimezone.Timezone = "Not/AZone"
	if _, err := (&PlanService{pack: &badTimezone}).planArrearsClear(items, now); err == nil {
		t.Fatal("bad timezone arrears clear accepted")
	}
	if err := appendPlanTerminatedInstruction(ctx, nil, &badTimezone, Plan{}, nil,
		now); err == nil {
		t.Fatal("bad timezone termination instruction accepted")
	}
	mismatch := *pack
	mismatch.Accounting.Penalties = append([]countrypack.PenaltyPolicy(nil),
		pack.Accounting.Penalties...)
	for index := range mismatch.Accounting.Penalties {
		if mismatch.Accounting.Penalties[index].Kind == planTerminationPenaltyKind {
			mismatch.Accounting.Penalties[index].Formula = domain.PercentOfTax
		}
	}
	if err := appendPlanTerminatedInstruction(ctx, nil, &mismatch, Plan{}, nil,
		now); err == nil {
		t.Fatal("mismatched penalty accepted for termination instruction")
	}
}

func TestDecodePlanUnwoundAcceptsVersionOneAndRejectsMalformedEvents(t *testing.T) {
	t.Parallel()
	valid := delivery.Event{
		ID: "evt-unwound", Source: accountingcontract.Source,
		Type: accountingcontract.EventType(PlanUnwoundAction), Action: PlanUnwoundAction,
		Subject: "plan-1", Data: []byte(planUnwoundEventBody(t, "plan-1", "JRN-1", "8000.00")),
	}
	answer, keep, err := decodePlanUnwound(valid)
	if err != nil || !keep || !answer.Standalone ||
		answer.EventID != "evt-unwound" || answer.Message != PlanUnwoundAction ||
		answer.Reference != "plan-1" || answer.LedgerReference != "JRN-1" ||
		answer.AcceleratedAmount != "8000.00" || answer.Outcome != InstructionStateAnswered {
		t.Fatalf("decoded unwound = %+v, %t, %v", answer, keep, err)
	}
	cases := []func(*delivery.Event){
		func(e *delivery.Event) { e.Data = []byte("{") },
		func(e *delivery.Event) {
			e.Data = []byte(`{"schema_id":"PlanSettled","schema_version":1,"plan_reference":"plan-1","journal_reference":"JRN-1","accelerated_amount":"8000.00"}`)
		},
		func(e *delivery.Event) { e.Data = []byte(planUnwoundEventBody(t, "", "JRN-1", "8000.00")) },
		func(e *delivery.Event) { e.Subject = "plan-2" },
		func(e *delivery.Event) { e.Data = []byte(planUnwoundEventBody(t, "plan-1", "", "8000.00")) },
		func(e *delivery.Event) { e.Data = []byte(planUnwoundEventBody(t, "plan-1", "JRN-1", "")) },
	}
	for index, mutate := range cases {
		event := valid
		mutate(&event)
		if _, keep, err := decodePlanUnwound(event); keep || !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("case %d: keep=%t err=%v, want malformed payload", index, keep, err)
		}
	}
}
