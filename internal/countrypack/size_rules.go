package countrypack

import (
	"slices"
	"strconv"
	"strings"
)

// FactFloor raises size only when every configured test matches.
type FactFloor struct {
	Rule      string `json:"rule"`
	Minimum   string `json:"minimum"`
	Employees *int   `json:"employees,omitempty"`
	TaxPaid   string `json:"taxPaid,omitempty"`
	Sector    string `json:"sector,omitempty"`
}

// SizeBounds constrain the final economic size before service routing.
type SizeBounds struct {
	Minimum string `json:"minimum,omitempty"`
	Maximum string `json:"maximum,omitempty"`
}

// SegmentComparison snapshots the actual value and the pack boundary.
// Empty values indicate unavailable facts, never an estimated amount.
type SegmentComparison struct {
	Rule      string `json:"rule"`
	Fact      string `json:"fact"`
	Value     string `json:"value"`
	Threshold string `json:"threshold"`
	Met       bool   `json:"met"`
}

func (p *Pack) checkSizeRules() error {
	if p.Sizes.HysteresisYears <= 0 {
		return invalid("sizes.hysteresisYears", "expected positive years")
	}
	seen := map[string]bool{}
	for _, floor := range p.Sizes.FactFloors {
		if strings.TrimSpace(floor.Rule) == "" || seen[floor.Rule] || !isSizeLevel(floor.Minimum) || !p.validFloorConditions(floor) {
			return invalid("sizes.factFloors", "invalid or duplicate size rule")
		}
		seen[floor.Rule] = true
	}
	for _, sub := range p.Subtypes {
		if sub.SizeBounds != nil && !sub.SizeBounds.valid() {
			return invalid("subtypes.sizeBounds", "invalid size bounds")
		}
	}
	return nil
}

func (p *Pack) validFloorConditions(f FactFloor) bool {
	if f.Employees != nil && *f.Employees <= 0 {
		return false
	}
	if f.TaxPaid != "" {
		value, err := parseMoneyMinor(f.TaxPaid, p.FractionalDigits)
		if err != nil || value <= 0 {
			return false
		}
	}
	if f.Sector != "" {
		return slices.ContainsFunc(p.Sectors, func(s Sector) bool { return s.Code == f.Sector })
	}
	return f.Employees != nil || f.TaxPaid != ""
}

func (b SizeBounds) valid() bool {
	if b.Minimum != "" && sizeRank(b.Minimum) == 0 {
		return false
	}
	if b.Maximum == "" {
		return b.Minimum != ""
	}
	return sizeRank(b.Maximum) > 0 && sizeRank(b.Minimum) <= sizeRank(b.Maximum)
}

type segmentAmounts struct {
	declared, assessed, turnover, paid int64
	assessedDecisive                   bool
}

func (p *Pack) segmentAmounts(f SegmentationFacts) (segmentAmounts, string) {
	var a segmentAmounts
	if f.EmployeeCount < 0 {
		return a, "employee_count_invalid"
	}
	if strings.TrimSpace(f.AnnualTurnover) == "" && f.AssessedTurnover == "" {
		return a, ReasonAnnualTurnoverMissing
	}
	var err error
	if f.AnnualTurnover != "" {
		a.declared, err = parseMoneyMinor(f.AnnualTurnover, p.FractionalDigits)
		if err != nil {
			return a, ReasonAnnualTurnoverInvalid
		}
	}
	if f.AssessedTurnover != "" {
		a.assessed, err = parseMoneyMinor(f.AssessedTurnover, p.FractionalDigits)
		if err != nil {
			return a, "assessed_turnover_invalid"
		}
	}
	if f.TaxPaid != "" {
		a.paid, err = parseMoneyMinor(f.TaxPaid, p.FractionalDigits)
		if err != nil {
			return a, "tax_paid_invalid"
		}
	}
	a.turnover = max(a.declared, a.assessed)
	a.assessedDecisive = f.AnnualTurnover == "" || a.assessed > a.declared
	return a, ""
}

func (p *Pack) compareSizeFacts(d *SizeDecision, f SegmentationFacts, a segmentAmounts) []SegmentComparison {
	if !f.EconomicActivity {
		return nil
	}
	boundary, _ := parseMoneyMinor(d.Threshold, p.FractionalDigits)
	comparisons := []SegmentComparison{{SizeRuleThreshold, "declared_turnover", f.AnnualTurnover, d.Threshold, f.AnnualTurnover != "" && a.declared >= boundary}}
	if f.AssessedTurnover != "" {
		comparisons = append(comparisons, SegmentComparison{SizeRuleThreshold, "assessed_turnover", f.AssessedTurnover, d.Threshold, a.assessed >= boundary})
		if a.assessedDecisive {
			d.Reasons = append(d.Reasons, "assessed_turnover_decisive")
		}
	}
	p.applyTradeFloors(d, f)
	for _, floor := range p.Sizes.FactFloors {
		tests := p.floorComparisons(floor, f, a.paid)
		comparisons = append(comparisons, tests...)
		if !slices.ContainsFunc(tests, func(test SegmentComparison) bool { return !test.Met }) {
			p.applySizeFloor(d, floor.Minimum, floor.Rule, floor.Rule)
		}
	}
	p.applySubtypeBounds(d, f.Subtype)
	return comparisons
}

func (p *Pack) floorComparisons(rule FactFloor, f SegmentationFacts, paid int64) []SegmentComparison {
	var tests []SegmentComparison
	if rule.Employees != nil {
		tests = append(tests, SegmentComparison{rule.Rule, "employee_count", strconv.Itoa(f.EmployeeCount), strconv.Itoa(*rule.Employees), f.EmployeeCount >= *rule.Employees})
	}
	if rule.TaxPaid != "" {
		threshold, _ := parseMoneyMinor(rule.TaxPaid, p.FractionalDigits)
		tests = append(tests, SegmentComparison{rule.Rule, "tax_paid", f.TaxPaid, rule.TaxPaid, f.TaxPaid != "" && paid >= threshold})
	}
	if rule.Sector != "" {
		tests = append(tests, SegmentComparison{rule.Rule, "primary_sector", f.PrimarySector, rule.Sector, f.PrimarySector == rule.Sector})
	}
	return tests
}

func (p *Pack) applySubtypeBounds(d *SizeDecision, subtype string) {
	sub, _ := p.FindSubtype(subtype)
	bounds := sub.SizeBounds
	if bounds == nil {
		return
	}
	p.applySizeFloor(d, bounds.Minimum, "size.subtype_minimum", "subtype_minimum."+subtype+"."+bounds.Minimum)
	if bounds.Maximum != "" && sizeRank(d.Size) > sizeRank(bounds.Maximum) {
		d.Size = bounds.Maximum
		d.RuleID = "size.subtype_maximum"
		d.Threshold = p.sizeThresholdForLevel(d.Size)
		d.Reasons = append(d.Reasons, "subtype_maximum."+subtype+"."+d.Size)
	}
}
