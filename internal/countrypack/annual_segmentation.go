package countrypack

// AnnualReview tracks a continuous spell below one assigned boundary.
type AnnualReview struct {
	Boundary          string
	YearsBelow        int
	HysteresisYears   int
	RecommendDemotion bool
}

// ReviewSegmentation compares the classified result with the assignment that
// remains in force until a transfer is accepted. Only crossing the cooling
// period produces a recommendation, even if the assignment stays unchanged.
func (p *Pack) ReviewSegmentation(boundary string, d SegmentationDecision, previous AnnualReview) AnnualReview {
	r := AnnualReview{Boundary: boundary, HysteresisYears: p.Sizes.HysteresisYears}
	if !d.belowBoundary(p.sizeBoundary(boundary)) {
		return r
	}
	r.YearsBelow = 1
	if previous.Boundary == boundary {
		r.YearsBelow += previous.YearsBelow
		if previous.YearsBelow >= previous.HysteresisYears && previous.HysteresisYears > 0 {
			r.HysteresisYears = previous.HysteresisYears
			return r
		}
	}
	r.RecommendDemotion = r.YearsBelow >= r.HysteresisYears
	return r
}

func (d SegmentationDecision) belowBoundary(boundary string) bool {
	if d.Outcome != SegmentationOutcomeClassified || d.Size == "" || d.ServiceGroup == ServiceGroupHNWI {
		return false
	}
	return boundary == ServiceGroupHNWI || sizeRank(d.Size) < sizeRank(boundary)
}

// TransferTarget compares a classification to the accepted assignment.
// A profile edit cannot shorten the annual cooling period.
func (p *Pack) TransferTarget(boundary string, d SegmentationDecision, cooled bool) string {
	if d.Outcome != SegmentationOutcomeClassified || d.Size == "" {
		return ""
	}
	boundary = p.sizeBoundary(boundary)
	if d.belowBoundary(boundary) && !cooled {
		return ""
	}
	target := d.Size
	if d.ServiceGroup == ServiceGroupHNWI {
		target = ServiceGroupHNWI
	}
	if target == boundary {
		return ""
	}
	if target == SizeLarge {
		return p.LargeTaxpayerSegmentCode()
	}
	return target
}

func (p *Pack) sizeBoundary(boundary string) string {
	if boundary == p.LargeTaxpayerSegmentCode() {
		return SizeLarge
	}
	return boundary
}
