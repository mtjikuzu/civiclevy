package party

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestProfileSegmentationBridge(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	sector := countrypack.Sector4690
	turnover := mustDecimal(t, "50000.00")
	zero := mustDecimal(t, "0.00")
	assets := mustDecimal(t, "5000000.00")
	publicBody := "public_body"
	exportIntent := true
	exportIntentFalse := false
	economic := true
	informal := true

	cases := []struct {
		name      string
		kind      string
		profile   Profile
		temporary bool
		wantSize  string
		wantGroup string
	}{
		{
			name:     "public body subtype sets minimum size",
			kind:     countrypack.PartyKindOrganisation,
			profile:  Profile{EconomicActivity: &economic, AnnualTurnover: &turnover, Subtype: &publicBody},
			wantSize: countrypack.SizeLarge, wantGroup: countrypack.ServiceGroupLarge,
		},
		{
			name: "4690 exporter uses mapped tax choice inputs",
			kind: countrypack.PartyKindOrganisation,
			profile: Profile{
				EconomicActivity: &economic, PrimarySector: &sector,
				AnnualTurnover: &turnover, ExportIntent: &exportIntent,
			},
			wantSize: countrypack.SizeMedium, wantGroup: countrypack.ServiceGroupSME,
		},
		{
			name: "zero-turnover economic individual",
			kind: countrypack.PartyKindIndividual,
			profile: Profile{
				EconomicActivity: &economic, AnnualTurnover: &zero,
				ImportIntent: &exportIntentFalse, ExportIntent: &exportIntentFalse,
			},
			wantSize: countrypack.SizeMicro, wantGroup: countrypack.ServiceGroupSME,
		},
		{
			name: "non-economic individual with zero turnover",
			kind: countrypack.PartyKindIndividual,
			profile: Profile{
				EconomicActivity: &exportIntentFalse, AnnualTurnover: &zero,
				ImportIntent: &exportIntentFalse, ExportIntent: &exportIntentFalse,
			},
			wantSize: countrypack.SizeIndividual, wantGroup: countrypack.ServiceGroupIndividual,
		},
		{
			name: "informal micro individual",
			kind: countrypack.PartyKindIndividual,
			profile: Profile{
				EconomicActivity: &economic, AnnualTurnover: &zero, InformalActivity: &informal,
			},
			wantSize: countrypack.SizeMicro, wantGroup: countrypack.ServiceGroupInformal,
		},
		{
			name: "high asset individual",
			kind: countrypack.PartyKindIndividual,
			profile: Profile{
				EconomicActivity: &economic, AnnualTurnover: &zero, DeclaredNetAssets: &assets,
			},
			wantSize: countrypack.SizeMicro, wantGroup: countrypack.ServiceGroupHNWI,
		},
		{
			name: "temporary light profile has no fabricated size",
			kind: countrypack.PartyKindIndividual,
			profile: Profile{
				EconomicActivity: &economic,
			},
			temporary: true,
			wantSize:  "", wantGroup: countrypack.ServiceGroupCustomsOnly,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			decision := EvaluateSegmentation(tc.kind, tc.profile, pack, tc.temporary)
			if decision.Outcome != countrypack.SegmentationOutcomeClassified || decision.Size != tc.wantSize || decision.ServiceGroup != tc.wantGroup {
				t.Fatalf("decision = %+v, want size %q group %q", decision, tc.wantSize, tc.wantGroup)
			}
		})
	}
}

func TestSegmentationInputsChanged(t *testing.T) {
	t.Parallel()
	economic := true
	sector := "6201"
	turnover := mustDecimal(t, "50000.00")
	employees := 0
	intent := false
	assets := mustDecimal(t, "0.00")
	informal := true
	base := Profile{
		EconomicActivity:  &economic,
		PrimarySector:     &sector,
		AnnualTurnover:    &turnover,
		EmployeeCount:     &employees,
		ImportIntent:      &intent,
		ExportIntent:      &intent,
		DeclaredNetAssets: &assets,
		InformalActivity:  &informal,
	}

	addressChanged := base
	addressChanged.Addresses = []Address{{Use: &sector, FirstLine: &sector}}
	if SegmentationInputsChanged(base, addressChanged) {
		t.Fatal("address change unexpectedly reported as segmentation input change")
	}

	otherTurnover := mustDecimal(t, "10000000.00")
	otherSector := countrypack.Sector4690
	otherEmployees := 2
	otherSubtype := "resident_individual"
	higherAssets := mustDecimal(t, "5000000.00")
	falseFlag := false
	trueFlag := true
	cases := []struct {
		name  string
		apply func(*Profile)
	}{
		{name: "subtype", apply: func(p *Profile) { p.Subtype = &otherSubtype }},
		{name: "economic activity", apply: func(p *Profile) { p.EconomicActivity = &falseFlag }},
		{name: "primary sector", apply: func(p *Profile) { p.PrimarySector = &otherSector }},
		{name: "annual turnover", apply: func(p *Profile) { p.AnnualTurnover = &otherTurnover }},
		{name: "employee count", apply: func(p *Profile) { p.EmployeeCount = &otherEmployees }},
		{name: "import intent", apply: func(p *Profile) { p.ImportIntent = &trueFlag }},
		{name: "export intent", apply: func(p *Profile) { p.ExportIntent = &trueFlag }},
		{name: "declared net assets", apply: func(p *Profile) { p.DeclaredNetAssets = &higherAssets }},
		{name: "informal activity", apply: func(p *Profile) { p.InformalActivity = &falseFlag }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			changed := base
			tc.apply(&changed)
			if !SegmentationInputsChanged(base, changed) {
				t.Fatalf("%s change was not detected", tc.name)
			}
			if SegmentationInputsChanged(changed, changed) {
				t.Fatalf("%s identical profiles reported as changed", tc.name)
			}
		})
	}
}

func mustDecimal(t *testing.T, value string) domain.Decimal {
	t.Helper()
	parsed, err := domain.ParseDecimal(value, 2)
	if err != nil {
		t.Fatalf("parse decimal %q: %v", value, err)
	}
	return parsed
}
