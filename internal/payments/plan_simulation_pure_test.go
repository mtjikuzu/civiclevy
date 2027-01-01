package payments

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const planTestDay = "2026-12-15"

func planTestPack(t *testing.T) (*countrypack.Pack, clock.Clock) {
	t.Helper()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	return pack, c
}

func planTestFacts() PlanFacts {
	return PlanFacts{
		AccountReference: "ACC-1", RegistrationReference: "REG-1",
		TaxpayerReference: "TP-1", TaxType: "vat", Currency: "example",
		Cutoff: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), Revision: 1,
		NotYetDue: "0.00",
	}
}

func planTestLiability(ref, due string, open map[string]string) PlanLiability {
	return PlanLiability{LiabilityReference: ref, Origin: "return", DueDate: due, OpenByComponent: open}
}

func planTestMoney(t *testing.T, pack *countrypack.Pack, raw string) domain.Money {
	t.Helper()
	money, err := pack.Money(raw)
	if err != nil {
		t.Fatal(err)
	}
	return money
}

func planValidationIssue(err error) (apiIssue, bool) {
	var validation *planValidationError
	if !errors.As(err, &validation) || len(validation.Issues) != 1 {
		return apiIssue{}, false
	}
	return apiIssue{Pointer: validation.Issues[0].Pointer, Reason: validation.Issues[0].Reason}, true
}

type apiIssue struct {
	Pointer string
	Reason  string
}

func planConflictReason(err error) domain.Code {
	var conflict domain.ConflictError
	if !errors.As(err, &conflict) {
		return ""
	}
	return conflict.Conflict().Reason
}

func TestValidatePlanSimulationAcceptsPackChoices(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	for _, method := range []string{PlanMethodAnnuity, PlanMethodEqualPrincipal, PlanMethodSeasonal, PlanMethodStepUp} {
		input, err := validatePlanSimulation(pack, PlanSimulationRequest{
			Track: countrypack.PlanTrackStandard, Instalments: 12, Method: method, DownPayment: "0.00",
		})
		if err != nil || input.Track != countrypack.PlanTrackStandard || input.Instalments != 12 ||
			input.Method != method || input.DownPayment.String() != "0.00" {
			t.Fatalf("input for %s = %+v, %v", method, input, err)
		}
	}
	input, err := validatePlanSimulation(pack, PlanSimulationRequest{
		Track: countrypack.PlanTrackHardship, Instalments: 24, Method: PlanMethodAnnuity, DownPayment: "0.00",
	})
	if err != nil || input.Track != countrypack.PlanTrackHardship {
		t.Fatalf("hardship input = %+v, %v", input, err)
	}
}

func TestValidatePlanSimulationRefusesEachField(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	cases := []struct {
		name string
		req  PlanSimulationRequest
		want apiIssue
	}{
		{"blank track", PlanSimulationRequest{Track: " ", Instalments: 12, Method: PlanMethodAnnuity, DownPayment: "0.00"},
			apiIssue{Pointer: planSimTrackPointer, Reason: planSimReasonTrackNotAllowed}},
		{"unknown track", PlanSimulationRequest{Track: "express", Instalments: 12, Method: PlanMethodAnnuity, DownPayment: "0.00"},
			apiIssue{Pointer: planSimTrackPointer, Reason: planSimReasonTrackNotAllowed}},
		{"zero instalments", PlanSimulationRequest{Track: "standard", Instalments: 0, Method: PlanMethodAnnuity, DownPayment: "0.00"},
			apiIssue{Pointer: planSimInstalmentsPointer, Reason: planSimReasonInvalidInstalments}},
		{"term too long", PlanSimulationRequest{Track: "standard", Instalments: 13, Method: PlanMethodAnnuity, DownPayment: "0.00"},
			apiIssue{Pointer: planSimInstalmentsPointer, Reason: planSimReasonTermTooLong}},
		{"method not allowed", PlanSimulationRequest{Track: "standard", Instalments: 12, Method: "balloon", DownPayment: "0.00"},
			apiIssue{Pointer: planSimMethodPointer, Reason: planSimReasonMethodNotAllowed}},
		{"blank method", PlanSimulationRequest{Track: "standard", Instalments: 12, Method: " ", DownPayment: "0.00"},
			apiIssue{Pointer: planSimMethodPointer, Reason: planSimReasonMethodNotAllowed}},
		{"negative down payment", PlanSimulationRequest{Track: "standard", Instalments: 12, Method: PlanMethodAnnuity, DownPayment: "-1.00"},
			apiIssue{Pointer: planSimDownPaymentPointer, Reason: planSimReasonInvalidMoney}},
		{"excess precision", PlanSimulationRequest{Track: "standard", Instalments: 12, Method: PlanMethodAnnuity, DownPayment: "1.001"},
			apiIssue{Pointer: planSimDownPaymentPointer, Reason: planSimReasonInvalidMoney}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			input, err := validatePlanSimulation(pack, tc.req)
			got, ok := planValidationIssue(err)
			if !ok || got != tc.want || input.Method != "" {
				t.Fatalf("validate = %+v, %v; want %+v", input, err, tc.want)
			}
		})
	}
}

func TestValidatePlanSimulationCollectsSeveralIssues(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	_, err := validatePlanSimulation(pack, PlanSimulationRequest{
		Track: "express", Instalments: 0, Method: "balloon", DownPayment: "bad",
	})
	var validation *planValidationError
	if !errors.As(err, &validation) || len(validation.Issues) != 4 {
		t.Fatalf("issues = %#v, %v; want four", validation, err)
	}
	if validation.Error() != "validation failed" {
		t.Fatalf("validation error text = %q", validation.Error())
	}
	if newPlanValidationError() != nil {
		t.Fatal("empty validation error is not nil")
	}
}

func TestValidatePlanSimulationRefusesDisabledMethods(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	pack.Payments.Plans.Methods = []string{PlanMethodEqualPrincipal}
	for _, method := range []string{PlanMethodSeasonal, PlanMethodStepUp, PlanMethodAnnuity} {
		_, err := validatePlanSimulation(pack, PlanSimulationRequest{
			Track: countrypack.PlanTrackStandard, Instalments: 3, Method: method, DownPayment: "0.00",
		})
		issue, ok := planValidationIssue(err)
		if !ok || issue.Pointer != planSimMethodPointer || issue.Reason != planSimReasonMethodNotAllowed {
			t.Fatalf("disabled %s: got %v, want method_not_allowed", method, err)
		}
	}
}

func TestPlanArrearsCountsOnlyPastDueCollectableCoveredDebt(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	facts := planTestFacts()
	facts.Liabilities = []PlanLiability{
		planTestLiability("LIA-1", "2026-12-01", map[string]string{
			"TAXLB": "1200.00", "RPPISTL": "50.00", "FEE": "0.00",
		}),
		planTestLiability("LIA-2", planTestDay, map[string]string{"TAXLB": "500.00"}),
		planTestLiability("LIA-3", "2026-12-20", map[string]string{"TAXLB": "400.00"}),
		planTestLiability("LIA-4", "", map[string]string{"TAXLB": "300.00"}),
		planTestLiability("LIA-5", "2026-11-01", map[string]string{"INTRES": "700.00"}),
		planTestLiability("LIA-6", "2026-11-01", map[string]string{"LPPEN": "80.00"}),
	}
	facts.Holds = []PlanHold{
		{HoldReference: "H-1", LiabilityReference: "LIA-5", StopsCollection: true},
		{HoldReference: "H-2", LiabilityReference: "LIA-6", StopsCollection: false},
	}
	got, err := planArrears(facts, pack, "example", planTestDay)
	if err != nil || got.Minor != 128000 || len(got.Covered) != 2 {
		t.Fatalf("arrears = %+v, %v", got, err)
	}
	if got.Covered[0].LiabilityReference != "LIA-1" || got.Covered[0].Amount != "1200.00" ||
		len(got.Covered[0].OpenByComponent) != 1 || got.Covered[0].OpenByComponent["TAXLB"] != "1200.00" {
		t.Fatalf("first covered = %+v", got.Covered[0])
	}
	if got.Covered[1].LiabilityReference != "LIA-6" || got.Covered[1].Amount != "80.00" {
		t.Fatalf("second covered = %+v", got.Covered[1])
	}
}

func TestPlanArrearsAccountWideCollectionHoldBlocksEverything(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	facts := planTestFacts()
	facts.Liabilities = []PlanLiability{
		planTestLiability("LIA-1", "2026-12-01", map[string]string{"TAXLB": "1200.00"}),
	}
	facts.Holds = []PlanHold{{HoldReference: "H-1", StopsCollection: true}}
	got, err := planArrears(facts, pack, "example", planTestDay)
	if err != nil || got.Minor != 0 || got.Covered == nil || len(got.Covered) != 0 {
		t.Fatalf("held arrears = %+v, %v", got, err)
	}
}

func TestPlanArrearsRejectsMalformedComponentAmount(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	facts := planTestFacts()
	facts.Liabilities = []PlanLiability{
		planTestLiability("LIA-1", "2026-12-01", map[string]string{"TAXLB": "bad"}),
	}
	if _, err := planArrears(facts, pack, "example", planTestDay); err == nil {
		t.Fatal("malformed component amount accepted")
	}
	valid := planTestFacts()
	valid.Liabilities = []PlanLiability{
		planTestLiability("LIA-1", "2026-12-01", map[string]string{"TAXLB": "10.00"}),
	}
	if _, err := planArrears(valid, pack, "", planTestDay); err == nil {
		t.Fatal("blank currency accepted")
	}
	uncovered := planTestFacts()
	uncovered.Liabilities = []PlanLiability{
		planTestLiability("LIA-1", "2026-12-01", map[string]string{"RPPISTL": "50.00"}),
	}
	if got, err := planArrears(uncovered, pack, "example", planTestDay); err != nil ||
		got.Minor != 0 || len(got.Covered) != 0 {
		t.Fatalf("non-coverable arrears = %+v, %v", got, err)
	}
}

func TestPlanCheckDownPaymentComparesShareAndArrears(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	share, err := domain.ParseDecimal("0.25", 9)
	if err != nil {
		t.Fatal(err)
	}
	pack.Payments.Plans.DownPaymentShare = share
	arrears := planTestMoney(t, pack, "1200.00")
	cases := []struct {
		name string
		down string
		want string
	}{
		{"minimum", "300.00", ""},
		{"below minimum", "299.99", planSimReasonDownPaymentSmall},
		{"whole arrears", "1200.00", ""},
		{"above arrears", "1200.01", planSimReasonDownPaymentLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := planCheckDownPayment(pack, planTestMoney(t, pack, tc.down), arrears)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("down payment = %v", err)
				}
				return
			}
			if got, ok := planValidationIssue(err); !ok || got.Reason != tc.want || got.Pointer != planSimDownPaymentPointer {
				t.Fatalf("down payment = %v, want %s", err, tc.want)
			}
		})
	}
	pack.Rounding = "unsupported"
	if err := planCheckDownPayment(pack, planTestMoney(t, pack, "300.00"), arrears); err == nil {
		t.Fatal("unsupported rounding accepted")
	}
	pack.Rounding = domain.HalfUp
	other, err := domain.NewMoney("other", pack.FractionalDigits, 30000)
	if err != nil {
		t.Fatal(err)
	}
	if err := planCheckDownPayment(pack, other, arrears); err == nil {
		t.Fatal("currency mismatch accepted")
	}
}

func TestPlanCheckArrearsRangeUsesPackBounds(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	cases := []struct {
		minor int64
		want  domain.Code
	}{
		{99999, domain.ReasonArrearsBelowPlanFloor},
		{100000, ""},
		{5000000, ""},
		{5000001, domain.ReasonArrearsAbovePlanCeiling},
	}
	for _, tc := range cases {
		err := planCheckArrearsRange(pack, tc.minor)
		if planConflictReason(err) != tc.want {
			t.Fatalf("minor %d = %v, want %q", tc.minor, err, tc.want)
		}
	}
	pack.Payments.Plans.ArrearsRange.Min = "bad"
	if err := planCheckArrearsRange(pack, 100000); err == nil {
		t.Fatal("invalid pack floor accepted")
	}
	pack.Payments.Plans.ArrearsRange.Min = "1000.00"
	pack.Payments.Plans.ArrearsRange.Max = "bad"
	if err := planCheckArrearsRange(pack, 100000); err == nil {
		t.Fatal("invalid pack ceiling accepted")
	}
}

func TestPlanCheckActivePlanAndPriorDefaults(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	facts := planTestFacts()
	if err := planCheckActivePlan(facts); err != nil {
		t.Fatalf("no active plan = %v", err)
	}
	facts.ActivePlan = "PLAN-1"
	if got := planConflictReason(planCheckActivePlan(facts)); got != domain.ReasonPlanAlreadyActive {
		t.Fatalf("active plan reason = %q", got)
	}
	facts = planTestFacts()
	pack.Payments.Plans.SelfService.MaxPriorDefaults = 1
	facts.PriorDefaults = 1
	if err := planCheckPriorDefaults(pack, facts); err != nil {
		t.Fatalf("within limit = %v", err)
	}
	facts.PriorDefaults = 2
	if got := planConflictReason(planCheckPriorDefaults(pack, facts)); got != domain.ReasonPriorDefault {
		t.Fatalf("prior default reason = %q", got)
	}
}

func TestPlanNotYetDuePassesBalanceFigureOrFormatsZero(t *testing.T) {
	t.Parallel()
	if got, err := planNotYetDue(planTestFacts(), "example", 2); err != nil || got != "0.00" {
		t.Fatalf("posted not yet due = %q, %v", got, err)
	}
	facts := planTestFacts()
	facts.NotYetDue = "75.00"
	if got, err := planNotYetDue(facts, "example", 2); err != nil || got != "75.00" {
		t.Fatalf("posted not yet due = %q, %v", got, err)
	}
	empty := planTestFacts()
	empty.NotYetDue = ""
	if got, err := planNotYetDue(empty, "example", 2); err != nil || got != "0.00" {
		t.Fatalf("empty not yet due = %q, %v", got, err)
	}
	blank := planTestFacts()
	blank.NotYetDue = ""
	if _, err := planNotYetDue(blank, "", 2); err == nil {
		t.Fatal("blank currency accepted")
	}
	if got := planReturnsDetail([]string{"ob-1", "ob-2"}); !strings.Contains(got, "ob-1") ||
		!strings.Contains(got, "ob-2") {
		t.Fatalf("multiple return detail = %q", got)
	}
}

func TestPlanScheduleComputesMonthlyInstalments(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	arrears := planTestMoney(t, pack, "1200.00")
	for _, method := range []string{PlanMethodAnnuity, PlanMethodEqualPrincipal} {
		input := planSimulationInput{Track: "standard", Instalments: 3, Method: method, DownPayment: planTestMoney(t, pack, "200.00")}
		got, err := planSchedule(pack, input, arrears, planTestDay)
		if err != nil || len(got) != 3 {
			t.Fatalf("schedule %s = %+v, %v", method, got, err)
		}
		var capital int64
		for index, item := range got {
			if item.Number != index+1 || item.DueDate != addMonthsClamped(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC), index+1) {
				t.Fatalf("instalment %d = %+v", index+1, item)
			}
			_, minor, err := domain.ParseMoneyInput(item.Capital, pack.FractionalDigits)
			if err != nil {
				t.Fatal(err)
			}
			capital += minor
		}
		if capital != 100000 {
			t.Fatalf("%s capital sum = %d, want 100000", method, capital)
		}
	}
}

func TestSeasonalScheduleFollowsDueMonthsAcrossYears(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	pack.Payments.Plans.SeasonalWeights = []int{3, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 2}
	input := planSimulationInput{Method: PlanMethodSeasonal, Instalments: 13, DownPayment: planTestMoney(t, pack, "100.00")}
	got, err := planSchedule(pack, input, planTestMoney(t, pack, "1800.00"), "2026-11-30")
	if err != nil || len(got) != 13 {
		t.Fatalf("seasonal schedule = %+v, %v", got, err)
	}
	for _, want := range []PlanSimulationInstalment{
		{1, "2026-12-30", "200.00", "170.00"},
		{2, "2027-01-30", "300.00", "150.00"},
		{3, "2027-02-28", "100.00", "120.00"},
		{13, "2027-12-30", "200.00", "20.00"},
	} {
		if item := got[want.Number-1]; item != want {
			t.Fatalf("instalment = %+v, want %+v", item, want)
		}
	}
}

func TestStepUpScheduleUsesPackRate(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	step, err := domain.ParseDecimal("0.5", 1)
	if err != nil {
		t.Fatal(err)
	}
	pack.Payments.Plans.StepUpRate = step
	input := planSimulationInput{Method: PlanMethodStepUp, Instalments: 3, DownPayment: planTestMoney(t, pack, "100.00")}
	got, err := planSchedule(pack, input, planTestMoney(t, pack, "2000.00"), planTestDay)
	if err != nil || len(got) != 3 {
		t.Fatalf("step_up schedule = %+v, %v", got, err)
	}
	for i, capital := range []string{"400.00", "600.00", "900.00"} {
		if got[i].Capital != capital {
			t.Fatalf("capital %d = %s, want %s", i+1, got[i].Capital, capital)
		}
	}
}

func TestVariableScheduleRequiresCapitalForEveryInstalment(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	for _, method := range []string{PlanMethodSeasonal, PlanMethodStepUp} {
		input := planSimulationInput{Method: method, Instalments: 3, DownPayment: planTestMoney(t, pack, "1199.99")}
		_, err := planSchedule(pack, input, planTestMoney(t, pack, "1200.00"), planTestDay)
		issue, ok := planValidationIssue(err)
		if !ok || issue.Pointer != planSimInstalmentsPointer || issue.Reason != planSimReasonInvalidInstalments {
			t.Fatalf("%s with only one cent to distribute: %v", method, err)
		}
	}
}

func TestPlanScheduleRefusesUnsupportedMethodAndInvalidPolicy(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	arrears := planTestMoney(t, pack, "1200.00")
	input := planSimulationInput{Track: "standard", Instalments: 3, Method: "balloon", DownPayment: planTestMoney(t, pack, "0.00")}
	if _, err := planSchedule(pack, input, arrears, planTestDay); !errors.Is(err, errPlanMethodNotSupported) {
		t.Fatalf("unsupported method = %v", err)
	}
	input.Method = PlanMethodAnnuity
	if _, err := planSchedule(pack, input, arrears, "bad-day"); err == nil {
		t.Fatal("invalid day accepted")
	}
	pack.Payments.Plans.InterestRates = nil
	if _, err := planSchedule(pack, input, arrears, planTestDay); !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("missing rate = %v", err)
	}
}

func TestAddMonthsClampedKeepsMonthEndBounds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		day    string
		months int
		want   string
	}{
		{"2026-01-31", 1, "2026-02-28"},
		{"2026-01-31", 2, "2026-03-31"},
		{"2028-01-31", 1, "2028-02-29"},
		{"2026-12-31", 1, "2027-01-31"},
	}
	for _, tc := range cases {
		base, err := time.Parse(time.DateOnly, tc.day)
		if err != nil {
			t.Fatal(err)
		}
		if got := addMonthsClamped(base, tc.months); got != tc.want {
			t.Fatalf("%s + %d months = %s, want %s", tc.day, tc.months, got, tc.want)
		}
	}
}
