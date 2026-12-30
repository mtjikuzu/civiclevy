package payments

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func planReadTestPlan() Plan {
	return Plan{
		Reference: "plan-1", AccountReference: "ACC-1", RegistrationReference: "REG-1",
		TaxpayerReference: "TP-1", TaxType: "vat", Currency: "example",
		Track: "standard", Instalments: 3, Method: PlanMethodAnnuity,
		Arrears: "300.00", DownPayment: "0.00", NotYetDue: "0.00",
		AcceptedTerms: true, TermsSHA256: "digest", State: PlanStateActive,
		Maker: "owner", Revision: 2,
		Schedule: []PlanInstalment{
			{Number: 1, DueDate: "2027-01-01", Capital: "90.00", Interest: "10.00"},
			{Number: 2, DueDate: "2027-02-01", Capital: "90.00", Interest: "10.00"},
			{Number: 3, DueDate: "2027-03-01", Capital: "90.00", Interest: "10.00"},
		},
	}
}

func TestBuildPlanSummaryShowsSettlementNextDueAndAcceleration(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	facts := []PlanInstalmentFact{
		{Number: 1, LiabilityReference: "LIA-1", DueDate: "2027-01-05", Amount: "100.00", State: "settled"},
		{Number: 2, LiabilityReference: "LIA-2", DueDate: "2027-02-10", Amount: "100.00", State: "open"},
		{Number: 3, LiabilityReference: "LIA-3", DueDate: "2027-03-01", Amount: "100.00", State: "open"},
	}
	cases := []struct {
		name        string
		plan        Plan
		facts       []PlanInstalmentFact
		wantSettled string
		wantNext    string
		wantStates  []string
	}{
		{"active", planReadTestPlan(), facts, "100.00", "2027-02-10",
			[]string{"settled", "open", "open"}},
		{"completed", func() Plan {
			plan := planReadTestPlan()
			plan.State = PlanStateCompleted
			return plan
		}(), []PlanInstalmentFact{
			{Number: 1, DueDate: "2027-01-01", Amount: "100.00", State: "settled"},
			{Number: 2, DueDate: "2027-02-01", Amount: "100.00", State: "settled"},
			{Number: 3, DueDate: "2027-03-01", Amount: "100.00", State: "settled"},
		}, "300.00", "", []string{"settled", "settled", "settled"}},
		{"terminated", func() Plan {
			plan := planReadTestPlan()
			plan.State = PlanStateTerminated
			plan.AcceleratedAmount = "200.00"
			return plan
		}(), []PlanInstalmentFact{
			{Number: 1, DueDate: "2027-01-01", Amount: "100.00", State: "settled"},
			{Number: 2, DueDate: "2027-02-01", Amount: "100.00", State: "unwound"},
			{Number: 3, DueDate: "2027-03-01", Amount: "100.00", State: "unwound"},
		}, "100.00", "", []string{"settled", "unwound", "unwound"}},
		{"not booked yet", func() Plan {
			plan := planReadTestPlan()
			plan.State = PlanStateDraft
			return plan
		}(), nil, "0.00", "2027-01-01", []string{"scheduled", "scheduled", "scheduled"}},
	}
	for _, tc := range cases {
		got, err := buildPlanSummary(tc.plan, tc.facts, pack)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got.Settled != tc.wantSettled || got.NextDueDay != tc.wantNext ||
			got.AcceleratedAmount != tc.plan.AcceleratedAmount || len(got.Schedule) != len(tc.wantStates) {
			t.Fatalf("%s: summary = %+v", tc.name, got)
		}
		for i, state := range tc.wantStates {
			if got.Schedule[i].State != state {
				t.Errorf("%s: instalment %d state = %q, want %q", tc.name, i+1, got.Schedule[i].State, state)
			}
		}
	}
	active, err := buildPlanSummary(planReadTestPlan(), facts, pack)
	if err != nil || active.Schedule[0].LiabilityReference != "LIA-1" ||
		active.Schedule[1].DueDate != "2027-02-10" || active.Schedule[1].LiabilityReference != "LIA-2" {
		t.Fatalf("active schedule = %+v, %v", active.Schedule, err)
	}
}

func TestBuildPlanSummaryFailsClosed(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	validFacts := []PlanInstalmentFact{{Number: 1, Amount: "100.00", State: "settled"}}
	cases := []struct {
		name  string
		plan  Plan
		facts []PlanInstalmentFact
		use   *countrypack.Pack
	}{
		{"missing pack", planReadTestPlan(), validFacts, nil},
		{"other currency", planReadTestPlan(), validFacts, pack},
		{"malformed amount", planReadTestPlan(), []PlanInstalmentFact{{Number: 1, Amount: "bad", State: "settled"}}, pack},
		{"negative amount", planReadTestPlan(), []PlanInstalmentFact{{Number: 1, Amount: "-1.00", State: "settled"}}, pack},
		{"unknown state", planReadTestPlan(), []PlanInstalmentFact{{Number: 1, Amount: "100.00", State: "other"}}, pack},
	}
	for _, tc := range cases {
		if tc.name == "other currency" {
			tc.plan.Currency = "other"
		}
		if _, err := buildPlanSummary(tc.plan, tc.facts, tc.use); !errors.Is(err, domain.ErrUnavailable) {
			t.Errorf("%s: err = %v, want unavailable", tc.name, err)
		}
	}
}

func planReadTestMandate() AccountMandate {
	return AccountMandate{
		Reference: "mandate-1", Client: "TP-1", RepresentativePrincipal: "agent-1",
		Actions: []string{planMandateAction}, TaxTypes: []string{"vat"},
		State: mandateStateAccepted, ValidFrom: "2026-01-01", ValidUntil: "2027-01-01",
	}
}

func TestCoversPlanMandateChecksDatesStateAndAction(t *testing.T) {
	t.Parallel()
	day := "2026-12-15"
	ended := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		change func(*AccountMandate)
		want   bool
	}{
		{"current", func(*AccountMandate) {}, true},
		{"open ended", func(m *AccountMandate) { m.ValidUntil = "" }, true},
		{"before start", func(m *AccountMandate) { m.ValidFrom = "2026-12-16" }, false},
		{"expired", func(m *AccountMandate) { m.ValidUntil = "2026-12-15" }, false},
		{"not accepted", func(m *AccountMandate) { m.State = "offered" }, false},
		{"ended", func(m *AccountMandate) { m.EndedAt = &ended }, false},
		{"wrong action", func(m *AccountMandate) { m.Actions = []string{"read_account"} }, false},
	}
	for _, tc := range cases {
		mandate := planReadTestMandate()
		tc.change(&mandate)
		if got := coversPlanMandate(mandate, day); got != tc.want {
			t.Errorf("%s = %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestPlanAgentPlansFiltersAndRefusesByMandate(t *testing.T) {
	t.Parallel()
	pack, c := planTestPack(t)
	actor := auth.Principal{ID: "agent-1", Roles: []auth.Role{auth.RoleApplicant}}
	rows := []storedPlan{{Reference: "plan-vat", TaxType: "vat"}, {Reference: "plan-paye", TaxType: "paye"}}
	mandate := planReadTestMandate()
	got, err := planAgentPlans(rows, []AccountMandate{mandate}, actor, "TP-1", pack, c.Now())
	if err != nil || len(got) != 1 || got[0].Reference != "plan-vat" {
		t.Fatalf("filtered plans = %+v, %v", got, err)
	}
	mandate.TaxTypes = nil
	got, err = planAgentPlans(rows, []AccountMandate{mandate}, actor, "TP-1", pack, c.Now())
	if err != nil || len(got) != 2 {
		t.Fatalf("all-type mandate = %+v, %v", got, err)
	}
	otherClient := planReadTestMandate()
	otherClient.Client = "TP-2"
	if _, err := planAgentPlans(rows, []AccountMandate{otherClient}, actor, "TP-1", pack, c.Now()); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("other client = %v", err)
	}
	otherActor := planReadTestMandate()
	otherActor.RepresentativePrincipal = "agent-2"
	if _, err := planAgentPlans(rows, []AccountMandate{otherActor}, actor, "TP-1", pack, c.Now()); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("other actor = %v", err)
	}
	wrongAction := planReadTestMandate()
	wrongAction.Actions = []string{"request_refund"}
	err = func() error {
		_, err := planAgentPlans(rows, []AccountMandate{wrongAction}, actor, "TP-1", pack, c.Now())
		return err
	}()
	var denied *domain.Error
	if !errors.As(err, &denied) || denied.Code() != domain.CodeForbidden ||
		denied.Reason() != domain.ReasonMandateActionMissing {
		t.Fatalf("wrong action = %v", err)
	}
}

func TestPlanLedgerReadErrorMapsUnavailable(t *testing.T) {
	t.Parallel()
	if got := planLedgerReadError(domain.ErrNotFound); !errors.Is(got, domain.ErrNotFound) {
		t.Fatalf("not found = %v", got)
	}
	if got := planLedgerReadError(context.Canceled); !errors.Is(got, context.Canceled) {
		t.Fatalf("canceled = %v", got)
	}
	if got := planLedgerReadError(context.DeadlineExceeded); !errors.Is(got, context.DeadlineExceeded) {
		t.Fatalf("deadline = %v", got)
	}
	if got := planLedgerReadError(errors.New("boom")); !errors.Is(got, domain.ErrUnavailable) {
		t.Fatalf("other = %v", got)
	}
}

func TestBuildPlanSummaryShowsNewLastDueDayAfterTailSetOff(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	plan := planReadTestPlan()
	plan.Schedule = make([]PlanInstalment, 10)
	facts := make([]PlanInstalmentFact, 10)
	dueDates := []string{"2027-01-01", "2027-02-01", "2027-03-01", "2027-04-01", "2027-05-01",
		"2027-06-01", "2027-07-01", "2027-08-01", "2027-09-01", "2027-10-01"}
	states := make([]string, 10)
	for index := range states {
		states[index] = planInstalmentOpen
	}
	states[8], states[9] = planInstalmentSettled, planInstalmentSettled
	for index, due := range dueDates {
		plan.Schedule[index] = PlanInstalment{Number: index + 1, DueDate: due, Capital: "90.00", Interest: "10.00"}
		facts[index] = PlanInstalmentFact{
			Number: index + 1, LiabilityReference: "LIA-" + strconv.Itoa(index+1),
			DueDate: due, Amount: "100.00", State: states[index],
		}
	}
	summary, err := buildPlanSummary(plan, facts, pack)
	if err != nil {
		t.Fatal(err)
	}
	if summary.NextDueDay != "2027-01-01" || summary.LastDueDay != "2027-08-01" ||
		summary.Settled != "200.00" || summary.Schedule[8].State != "settled" ||
		summary.Schedule[9].State != "settled" || summary.Schedule[7].State != "open" {
		t.Fatalf("reduced summary = %+v", summary)
	}
}
