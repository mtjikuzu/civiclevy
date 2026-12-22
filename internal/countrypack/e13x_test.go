package countrypack

import "testing"

func TestE13xDecisiveAssessment(t *testing.T) {
	t.Parallel()
	p := segmentationPack(t)
	f := baseSegmentationFacts()
	f.AnnualTurnover = "9999999.99"
	f.AssessedTurnover = "10000000"
	d := p.EvaluateSegmentation(f)
	if d.Size != SizeLarge || !containsReason(d.Reasons, "assessed_turnover_decisive") {
		t.Fatalf("assessment: %+v", d)
	}
	checkComparison(t, d, "assessed_turnover", f.AssessedTurnover, "10000000.00", true)
	f.AnnualTurnover = ""
	if got := p.EvaluateSegmentation(f); got.Size != SizeLarge {
		t.Fatal(got)
	}
	f.AnnualTurnover = "10000001"
	if got := p.EvaluateSegmentation(f); containsReason(got.Reasons, "assessed_turnover_decisive") || got.Size != SizeLarge {
		t.Fatal(got)
	}
}

func checkComparison(t *testing.T, d SegmentationDecision, fact, value, threshold string, met bool) {
	t.Helper()
	for _, c := range d.Comparisons {
		if c.Fact == fact && c.Value == value && c.Threshold == threshold && c.Met == met {
			return
		}
	}
	t.Fatalf("missing %s comparison in %+v", fact, d)
}

func TestE13xHeadcountAndPaidTaxExplainBothResults(t *testing.T) {
	t.Parallel()
	p := segmentationPack(t)
	for _, tc := range []struct {
		count                 int
		employees, paid, size string
	}{
		{49, "49", "99999.99", SizeMicro}, {50, "50", "100000", SizeMedium}, {50, "50", "99999.99", SizeMicro}, {49, "49", "100000", SizeMicro},
	} {
		f := baseSegmentationFacts()
		f.EmployeeCount = tc.count
		f.TaxPaid = tc.paid
		d := p.EvaluateSegmentation(f)
		if d.Size != tc.size {
			t.Fatal(d)
		}
		checkComparison(t, d, "employee_count", tc.employees, "50", tc.count == 50)
		checkComparison(t, d, "tax_paid", tc.paid, "100000.00", tc.paid == "100000")
	}
}

func TestE13xPublicBodyMinimum(t *testing.T) {
	t.Parallel()
	f := baseSegmentationFacts()
	f.Kind = PartyKindOrganisation
	f.Subtype = "public_body"
	f.AnnualTurnover = "100000"
	d := segmentationPack(t).EvaluateSegmentation(f)
	if d.Size != SizeLarge || d.ServiceGroup != ServiceGroupLarge || !containsReason(d.Reasons, "subtype_minimum.public_body.large") {
		t.Fatal(d)
	}
}

func TestE13xResidentMaximumPreservesWealthRouting(t *testing.T) {
	t.Parallel()
	f := baseSegmentationFacts()
	f.Subtype = "resident_individual"
	f.AnnualTurnover = "10000000"
	f.DeclaredNetAssets = "5000000"
	d := segmentationPack(t).EvaluateSegmentation(f)
	if d.Size != SizeMedium || d.ServiceGroup != ServiceGroupHNWI || !containsReason(d.Reasons, "subtype_maximum.resident_individual.medium") {
		t.Fatal(d)
	}
	checkComparison(t, d, "declared_net_assets", f.DeclaredNetAssets, "5000000.00", true)
}

func TestE13xStrategicSectorFloorThenSubtypeCap(t *testing.T) {
	t.Parallel()
	p := segmentationPack(t)
	f := baseSegmentationFacts()
	f.EmployeeCount = 100
	f.PrimarySector = Sector4690
	d := p.EvaluateSegmentation(f)
	if d.Size != SizeLarge || d.SizeDecision.RuleID != "size.strategic_employer" {
		t.Fatal(d)
	}
	checkComparison(t, d, "primary_sector", Sector4690, Sector4690, true)
	checkComparison(t, d, "tax_paid", "", "100000.00", false)
	f.Subtype = "resident_individual"
	if got := p.EvaluateSegmentation(f); got.Size != SizeMedium || got.ServiceGroup != ServiceGroupSME {
		t.Fatal(got)
	}
	f.PrimarySector = "6201"
	if got := p.EvaluateSegmentation(f); got.Size != SizeMicro {
		t.Fatal(got)
	}
}

func TestE13xInvalidInputs(t *testing.T) {
	t.Parallel()
	p := segmentationPack(t)
	f := baseSegmentationFacts()
	f.AssessedTurnover = "-1"
	assertRefusedFacts(t, p.EvaluateSegmentation(f), []string{"assessed_turnover_invalid"})
	f.AssessedTurnover = ""
	f.TaxPaid = "0.001"
	assertRefusedFacts(t, p.EvaluateSegmentation(f), []string{"tax_paid_invalid"})
	f.EmployeeCount = -1
	assertRefusedFacts(t, p.EvaluateSegmentation(f), []string{"employee_count_invalid"})
}

func TestE13xLoadRejectsInvalidRules(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		key   string
		value any
	}{
		{"employees", 0}, {"taxPaid", "0.001"}, {"sector", "unknown"}, {"minimum", "huge"}, {"rule", ""}, {"rule", "size.strategic_employer"},
	} {
		_, err := loadMutated(t, func(m map[string]any) {
			floor := arr(obj(m, "sizes"), "factFloors")[0].(map[string]any)
			set(floor, tc.key, tc.value)
		})
		if err == nil {
			t.Errorf("accepted %s=%v", tc.key, tc.value)
		}
	}
	for _, bounds := range []SizeBounds{{}, {Minimum: "huge"}, {Maximum: "huge"}, {Minimum: SizeMedium, Maximum: SizeSmall}} {
		_, err := loadMutated(t, func(m map[string]any) {
			set(arr(m, "subtypes")[0].(map[string]any), "sizeBounds", bounds)
		})
		if err == nil {
			t.Errorf("accepted bounds %+v", bounds)
		}
	}
}
