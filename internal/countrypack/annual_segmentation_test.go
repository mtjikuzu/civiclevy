package countrypack

import "testing"

func TestHysteresisRequiresPositiveYears(t *testing.T) {
	t.Parallel()
	p := segmentationPack(t)
	for _, years := range []int{0, -1} {
		p.Sizes.HysteresisYears = years
		if err := p.validate(testClock().Now()); err == nil {
			t.Fatalf("accepted %d years", years)
		}
	}
}

func TestAnnualReviewUsesAssignedBoundaryAndConfiguredPeriod(t *testing.T) {
	t.Parallel()
	p := segmentationPack(t)
	p.Sizes.HysteresisYears = 3
	d := SegmentationDecision{Outcome: SegmentationOutcomeClassified, Size: SizeSmall, ServiceGroup: ServiceGroupSME}
	first := p.ReviewSegmentation(SizeLarge, d, AnnualReview{})
	second := p.ReviewSegmentation(SizeLarge, d, first)
	third := p.ReviewSegmentation(SizeLarge, d, second)
	if second.RecommendDemotion || !third.RecommendDemotion {
		t.Fatal(second, third)
	}
	if fourth := p.ReviewSegmentation(SizeLarge, d, third); fourth.RecommendDemotion || fourth.YearsBelow != 4 {
		t.Fatal(fourth)
	}
	if r := p.ReviewSegmentation(SizeMedium, d, second); r.YearsBelow != 1 {
		t.Fatal(r)
	}
	if r := p.ReviewSegmentation(ServiceGroupHNWI, d, second); r.YearsBelow != 1 {
		t.Fatal(r)
	}
	d.ServiceGroup = ServiceGroupHNWI
	if r := p.ReviewSegmentation(SizeLarge, d, second); r.YearsBelow != 0 {
		t.Fatal(r)
	}
}
