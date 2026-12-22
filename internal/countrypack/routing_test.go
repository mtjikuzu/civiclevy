package countrypack

import "testing"

func TestE12lRoutingPriorityWildcardsAndFallback(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	p.Routing.Rules = []RoutingRule{
		{ID: "broad", Priority: 100, Region: "NORTH", Office: "A"},
		{ID: "specific", Priority: 10, Region: "NORTH", DistrictCode: "DIST-B", PartyKind: PartyKindOrganisation, DeclaredSize: SizeMedium, Office: "B"},
	}
	if err := p.checkRoutingRules(); err != nil {
		t.Fatal(err)
	}
	facts := RoutingFacts{"NORTH", "DIST-B", PartyKindOrganisation, SizeMedium}
	for _, tc := range []struct {
		name     string
		facts    RoutingFacts
		assisted string
		want     OfficeRoute
	}{
		{"specific", facts, "", OfficeRoute{"B", "specific"}},
		{"different district", RoutingFacts{"NORTH", "DIST-A", PartyKindOrganisation, SizeMedium}, "", OfficeRoute{"A", "broad"}},
		{"different kind", RoutingFacts{"NORTH", "DIST-B", PartyKindIndividual, SizeMedium}, "", OfficeRoute{"A", "broad"}},
		{"different size", RoutingFacts{"NORTH", "DIST-B", PartyKindOrganisation, SizeSmall}, "", OfficeRoute{"A", "broad"}},
		{"different region", RoutingFacts{"SOUTH", "DIST-B", PartyKindOrganisation, SizeMedium}, "", OfficeRoute{"A", "default"}},
		{"assisted", facts, "A", OfficeRoute{"A", "assisted"}},
		{"large overrides assisted", RoutingFacts{DeclaredSize: SizeLarge}, "A", OfficeRoute{"B", "large"}},
	} {
		if got := p.RouteApplication(tc.facts, tc.assisted); got != tc.want {
			t.Errorf("%s: got %+v want %+v", tc.name, got, tc.want)
		}
	}
}

func TestE12lRejectInvalidRoutingAtLoad(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		field string
		value any
	}{
		{"id", ""}, {"id", "south"}, {"id", "large"}, {"priority", 0}, {"priority", 100}, {"office", "Z"},
		{"region", "unknown"}, {"districtCode", "unknown"}, {"partyKind", "unknown"}, {"declaredSize", "unknown"},
	} {
		_, err := loadMutated(t, func(m map[string]any) { set(arr(obj(m, "routing"), "rules")[0].(map[string]any), tc.field, tc.value) })
		assertNamedFailure(t, err, routingRulesSetting, "")
	}
	_, err := loadMutated(t, func(m map[string]any) { delete(obj(m, "profileFollowUp"), "largeTaxpayerOffice") })
	assertNamedFailure(t, err, "profileFollowUp.largeTaxpayerOffice", "")
}
