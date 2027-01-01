package countrypack

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/approval"
)

const planApprovalsJSON = `{
  "plan": {"chain": [{"role": "supervisor", "minimum": 1}]},
  "plan_termination": {"chain": [
    {"role": "supervisor", "minimum": 1},
    {"role": "commissioner", "minimum": 1}
  ]}
}`

func paymentsPlans(m map[string]any) map[string]any {
	return obj(obj(m, "payments"), "plans")
}

func paymentsPlanTrack(m map[string]any, track string) map[string]any {
	return obj(obj(paymentsPlans(m), "tracks"), track)
}

func TestReferencePackSetsPlanEligibility(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	plans := p.Payments.Plans
	if plans.ArrearsRange.Min != "1000.00" || plans.ArrearsRange.Max != "50000.00" {
		t.Fatalf("arrears range = %+v", plans.ArrearsRange)
	}
	if floor, err := p.MoneyMinor(plans.ArrearsRange.Min); err != nil || floor != 100000 {
		t.Fatalf("arrears floor = %d, %v; want 100000", floor, err)
	}
	if plans.Tracks[PlanTrackStandard].MaxTermMonths != 12 || plans.Tracks[PlanTrackHardship].MaxTermMonths != 36 {
		t.Fatalf("tracks = %+v", plans.Tracks)
	}
	if !slices.Equal(plans.Methods, planMethods) {
		t.Fatalf("methods = %v", plans.Methods)
	}
	if plans.StepUpRate.String() != "0.05" || !slices.Equal(plans.SeasonalWeights, []int{1, 1, 1, 2, 2, 2, 3, 3, 3, 2, 2, 2}) {
		t.Fatalf("step = %s, weights = %v", plans.StepUpRate, plans.SeasonalWeights)
	}
}

func TestReferencePackSetsPlanRepaymentTerms(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	plans := p.Payments.Plans
	if plans.DownPaymentShare.String() != "0.00" || plans.DownPaymentRequired() {
		t.Fatalf("down payment share = %q, required = %v", plans.DownPaymentShare, plans.DownPaymentRequired())
	}
	if plans.GraceDays != 14 || plans.ReminderDays != 7 || plans.DownPaymentDays != 30 {
		t.Fatalf("days = grace %d reminder %d down payment %d", plans.GraceDays, plans.ReminderDays, plans.DownPaymentDays)
	}
	if plans.SelfService.MaxArrears != "10000.00" || plans.SelfService.MaxTermMonths != 12 ||
		plans.SelfService.MaxPriorDefaults != 0 {
		t.Fatalf("self service band = %+v", plans.SelfService)
	}
}

func TestReferencePackSetsPlanDefaultHandling(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	plans := p.Payments.Plans
	if plans.DefaultAction != PlanDefaultTerminate || plans.TerminationPenalty != "fixed" {
		t.Fatalf("default action = %q, termination penalty = %q", plans.DefaultAction, plans.TerminationPenalty)
	}
	for _, day := range []string{p.ValidFrom, p.ValidUntil} {
		row, err := plans.InterestRates.Lookup(p, day)
		if err != nil || row.Value.String() != "0.10" {
			t.Fatalf("plan interest on %s = %+v, %v", day, row, err)
		}
	}
}

func TestPaymentsPlansDownPaymentRequired(t *testing.T) {
	t.Parallel()
	for share, want := range map[string]bool{"0": false, "0.00": false, "0.25": true, "1": true} {
		p, err := loadMutated(t, func(m map[string]any) {
			paymentsPlans(m)["downPaymentShare"] = share
		})
		if err != nil {
			t.Fatalf("share %s: %v", share, err)
		}
		if got := p.Payments.Plans.DownPaymentRequired(); got != want {
			t.Errorf("DownPaymentRequired(%s) = %v, want %v", share, got, want)
		}
	}
}

func TestPaymentsPlansUnknownMethodFailsListingMethods(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		paymentsPlans(m)["methods"] = []string{PlanMethodAnnuity, "balloon"}
	})
	want := append([]string{planMethodsSetting}, planMethods...)
	for _, text := range want {
		if err == nil || !strings.Contains(err.Error(), text) {
			t.Fatalf("want %q in error, got %v", text, err)
		}
	}
	if strings.Contains(err.Error(), "balloon") {
		t.Fatalf("error exposes unknown method: %v", err)
	}
}

func TestPaymentsPlansAcceptsValidVariants(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"all methods", func(m map[string]any) {
			paymentsPlans(m)["methods"] = planMethods
		}},
		{"only fixed methods", func(m map[string]any) {
			plans := paymentsPlans(m)
			plans["methods"] = []string{PlanMethodAnnuity, PlanMethodEqualPrincipal}
			delete(plans, "stepUpRate")
			delete(plans, "seasonalWeights")
		}},
		{"full down payment", func(m map[string]any) {
			paymentsPlans(m)["downPaymentShare"] = "1.00"
		}},
		{"zero grace", func(m map[string]any) {
			paymentsPlans(m)["graceDays"] = 0
		}},
		{"propose default", func(m map[string]any) {
			paymentsPlans(m)["defaultAction"] = PlanDefaultPropose
		}},
		{"other penalty formula", func(m map[string]any) {
			paymentsPlans(m)["terminationPenalty"] = "percent_of_tax"
		}},
		{"self service at bounds", func(m map[string]any) {
			plans := paymentsPlans(m)
			plans["selfService"] = map[string]any{
				"maxArrears": "50000.00", "maxTermMonths": 36, "maxPriorDefaults": 2,
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := loadMutated(t, tc.mutate); err != nil {
				t.Fatalf("valid mutation refused: %v", err)
			}
		})
	}
}

func TestPaymentsPlansRejectsInvalidConfiguration(t *testing.T) {
	t.Parallel()
	for _, tc := range paymentsPlansInvalidCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, tc.setting, tc.notValue)
		})
	}
}

func paymentsPlansInvalidCases() []validationCase {
	plan := paymentsPlans
	return []validationCase{
		{"missing plans", PlanSetting, "", func(m map[string]any) { delete(obj(m, "payments"), "plans") }},
		{"floor none", planArrearsRangeSetting + ".min", "", func(m map[string]any) {
			obj(plan(m), "arrearsRange")["min"] = "0.00"
		}},
		{"floor malformed", planArrearsRangeSetting + ".min", "abc", func(m map[string]any) {
			obj(plan(m), "arrearsRange")["min"] = "abc"
		}},
		{"ceiling none", planArrearsRangeSetting + ".max", "", func(m map[string]any) {
			obj(plan(m), "arrearsRange")["max"] = "0.00"
		}},
		{"ceiling malformed", planArrearsRangeSetting + ".max", "abc", func(m map[string]any) {
			obj(plan(m), "arrearsRange")["max"] = "abc"
		}},
		{"ceiling below floor", planArrearsRangeSetting, "", func(m map[string]any) {
			obj(plan(m), "arrearsRange")["max"] = "1000.00"
		}},
		{"missing track", planTracksSetting, "", func(m map[string]any) {
			delete(obj(plan(m), "tracks"), PlanTrackStandard)
		}},
		{"unknown track", planTracksSetting, "express", func(m map[string]any) {
			obj(plan(m), "tracks")["express"] = map[string]any{"maxTermMonths": 6}
		}},
		{"standard term none", planTracksSetting + "." + PlanTrackStandard + planMaxTermMonths, "", func(m map[string]any) {
			paymentsPlanTrack(m, PlanTrackStandard)["maxTermMonths"] = 0
		}},
		{"hardship term none", planTracksSetting + "." + PlanTrackHardship + planMaxTermMonths, "", func(m map[string]any) {
			paymentsPlanTrack(m, PlanTrackHardship)["maxTermMonths"] = 0
		}},
		{"no methods", planMethodsSetting, "", func(m map[string]any) {
			plan(m)["methods"] = []string{}
		}},
		{"repeated method", planMethodsSetting, "", func(m map[string]any) {
			plan(m)["methods"] = []string{PlanMethodAnnuity, PlanMethodAnnuity}
		}},
		{"unknown method", planMethodsSetting, "balloon", func(m map[string]any) {
			plan(m)["methods"] = []string{"balloon"}
		}},
		{"missing step", planStepUpSetting, "", func(m map[string]any) {
			delete(plan(m), "stepUpRate")
		}},
		{"missing month", planWeightsSetting, "", func(m map[string]any) {
			plan(m)["seasonalWeights"] = []int{1, 2, 3}
		}},
		{"zero weight", planWeightsSetting, "", func(m map[string]any) {
			plan(m)["seasonalWeights"] = []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 0}
		}},
		{"share missing", planShareSetting, "", func(m map[string]any) {
			delete(plan(m), "downPaymentShare")
		}},
		{"share above one", planShareSetting, "1.50", func(m map[string]any) {
			plan(m)["downPaymentShare"] = "1.50"
		}},
		{"missing interest rates", planInterestSetting, "", func(m map[string]any) {
			delete(plan(m), "interestRates")
		}},
		{"interest rate missing value", planInterestSetting, "", func(m map[string]any) {
			plan(m)["interestRates"] = []any{map[string]any{"id": "plan-interest", "from": "2026-01-01"}}
		}},
		{"negative grace", planGraceSetting, "", func(m map[string]any) {
			plan(m)["graceDays"] = -1
		}},
		{"no reminder days", planReminderSetting, "", func(m map[string]any) {
			plan(m)["reminderDays"] = 0
		}},
		{"no down payment days", planDownPaymentDaysSetting, "", func(m map[string]any) {
			plan(m)["downPaymentDays"] = 0
		}},
		{"self service arrears malformed", planSelfServiceSetting + planMaxArrears, "abc", func(m map[string]any) {
			obj(plan(m), "selfService")["maxArrears"] = "abc"
		}},
		{"self service arrears below floor", planSelfServiceSetting + planMaxArrears, "", func(m map[string]any) {
			obj(plan(m), "selfService")["maxArrears"] = "500.00"
		}},
		{"self service arrears above ceiling", planSelfServiceSetting + planMaxArrears, "", func(m map[string]any) {
			obj(plan(m), "selfService")["maxArrears"] = "60000.00"
		}},
		{"self service term none", planSelfServiceSetting + planMaxTermMonths, "", func(m map[string]any) {
			obj(plan(m), "selfService")["maxTermMonths"] = 0
		}},
		{"self service term beyond track", planSelfServiceSetting + planMaxTermMonths, "", func(m map[string]any) {
			obj(plan(m), "selfService")["maxTermMonths"] = 37
		}},
		{"self service prior defaults negative", planSelfServiceSetting + planMaxPriorDefaults, "", func(m map[string]any) {
			obj(plan(m), "selfService")["maxPriorDefaults"] = -1
		}},
		{"unknown default action", planDefaultSetting, "waive", func(m map[string]any) {
			plan(m)["defaultAction"] = "waive"
		}},
		{"unknown termination penalty", planPenaltySetting, "bonus", func(m map[string]any) {
			plan(m)["terminationPenalty"] = "bonus"
		}},
	}
}

func TestReferencePackConfiguresPlanApprovals(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	plan, err := p.PaymentsApproval("plan")
	if err != nil {
		t.Fatal(err)
	}
	plan.Maker = "maker"
	if progress, err := plan.Evaluate([]approval.Vote{{Signer: "supervisor-1", Role: "supervisor"}}); err != nil || !progress.Complete {
		t.Fatalf("plan review = %+v, %v; want complete", progress, err)
	}
	termination, err := p.PaymentsApproval("plan_termination")
	if err != nil {
		t.Fatal(err)
	}
	termination.Maker = "maker"
	progress, err := termination.Evaluate([]approval.Vote{{Signer: "supervisor-1", Role: "supervisor"}})
	if err != nil || progress.Complete || progress.NextRole != "commissioner" {
		t.Fatalf("first termination vote = %+v, %v; want commissioner next", progress, err)
	}
	if _, err := p.PaymentsApproval("unknown"); err == nil {
		t.Fatal("unknown payments approval kind accepted")
	}
}

func loadPaymentsPlanApprovals(t *testing.T, raw string) (*Pack, error) {
	t.Helper()
	return loadMutated(t, func(m map[string]any) {
		obj(m, "payments")["approvals"] = json.RawMessage(raw)
	})
}

func TestPaymentsPlanApprovalsApproveAndValidate(t *testing.T) {
	t.Parallel()
	p, err := loadPaymentsPlanApprovals(t, planApprovalsJSON)
	if err != nil {
		t.Fatal(err)
	}
	if review, err := p.PaymentsApproval("plan"); err != nil || len(review.Schedule.Chain) != 1 {
		t.Fatalf("plan approval = %+v, %v", review, err)
	}
	if review, err := p.PaymentsApproval("plan_termination"); err != nil || len(review.Schedule.Chain) != 2 {
		t.Fatalf("plan termination approval = %+v, %v", review, err)
	}
	for name, raw := range map[string]string{
		"unknown role": `{"plan":{"chain":[{"role":"unknown","minimum":1}]}}`,
		"blank kind":   `{" ":{"chain":[{"role":"supervisor","minimum":1}]}}`,
		"empty":        `{"plan":{}}`,
		"bad lower":    `{"plan":{"bands":[{"from":"-1","chain":[{"role":"supervisor","minimum":1}]}]}}`,
		"bad upper":    `{"plan":{"bands":[{"from":"0","until":"1.001","chain":[{"role":"supervisor","minimum":1}]}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := loadPaymentsPlanApprovals(t, raw)
			if err == nil || !strings.Contains(err.Error(), paymentsApprovals) {
				t.Fatalf("load %s = %v, want payments.approvals failure", raw, err)
			}
		})
	}
	p, err = loadMutated(t, func(m map[string]any) {
		delete(obj(m, "payments"), "approvals")
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.PaymentsApproval("plan"); err == nil {
		t.Fatal("unconfigured plan approval accepted")
	}
}
