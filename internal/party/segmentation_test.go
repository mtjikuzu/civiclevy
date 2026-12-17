package party

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestProfileSegmentationBridge(t *testing.T) {
	t.Parallel()
	pack, err := countrypack.Default(clock.NewFixedClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	sector := countrypack.Sector4690
	turnover := mustDecimal(t, "50000.00")
	zero := mustDecimal(t, "0.00")
	assets := mustDecimal(t, "5000000.00")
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

func mustDecimal(t *testing.T, value string) domain.Decimal {
	t.Helper()
	parsed, err := domain.ParseDecimal(value, 2)
	if err != nil {
		t.Fatalf("parse decimal %q: %v", value, err)
	}
	return parsed
}
