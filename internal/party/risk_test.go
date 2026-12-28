package party

import (
	"reflect"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestR12aRiskBridgeMapsExplicitInputsOnly(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	importIntent := true
	exportOnly := false
	employees := 0
	refund := mustDecimal(t, "50000.00")
	turnover := mustDecimal(t, "0.00")
	incorporated := "2026-12-01"
	sector := "4690"
	profile := Profile{
		ImportIntent:      &importIntent,
		ExportIntent:      &exportOnly,
		EmployeeCount:     &employees,
		ExpectedRefund:    &refund,
		AnnualTurnover:    &turnover,
		IncorporationDate: &incorporated,
		PrimarySector:     &sector,
	}
	facts := RiskFacts(countrypack.PartyKindOrganisation, profile, "2026-12-01", "2026-12-15")
	if facts.Kind != countrypack.PartyKindOrganisation || !facts.ImportIntent ||
		facts.FirstImportIntentOn != "2026-12-01" || facts.ExpectedRefund != "50000.00" ||
		facts.IncorporationDate != "2026-12-01" || facts.EmployeeCount == nil ||
		*facts.EmployeeCount != 0 || facts.AnnualTurnover != "0.00" || facts.AssessedOn != "2026-12-15" {
		t.Fatalf("risk facts = %+v", facts)
	}
	want := []string{countrypack.ReasonNewImporterExpectedRefund, countrypack.ReasonPossibleShellCompany}
	decision := EvaluateRisk(countrypack.PartyKindOrganisation, profile, pack, "2026-12-01", "2026-12-15")
	if decision.Outcome != countrypack.RiskOutcomeReview || !reflect.DeepEqual(decision.Reasons, want) {
		t.Fatalf("decision = %+v, want reasons %v", decision, want)
	}
}

func TestR12aRiskBridgeKeepsMissingInputsAbsent(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	incorporated := "2026-12-01"
	light := Profile{IncorporationDate: &incorporated}
	facts := RiskFacts(countrypack.PartyKindOrganisation, light, "", "2026-12-15")
	if facts.ImportIntent || facts.ExpectedRefund != "" || facts.AnnualTurnover != "" ||
		facts.EmployeeCount != nil || facts.FirstImportIntentOn != "" {
		t.Fatalf("light risk facts = %+v", facts)
	}
	decision := EvaluateRisk(countrypack.PartyKindOrganisation, light, pack, "", "2026-12-15")
	if decision.Outcome != countrypack.RiskOutcomeStandard || len(decision.Reasons) != 0 {
		t.Fatalf("light decision = %+v, want standard without shell", decision)
	}
	if ImportIntentDeclared(light) || profileFlag(light.ImportIntent) {
		t.Fatal("missing import intent must not be declared")
	}
	falseFlag := false
	if ImportIntentDeclared(Profile{ImportIntent: &falseFlag}) {
		t.Fatal("false import intent must not be declared")
	}
}
