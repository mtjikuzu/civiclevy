package countrypack

import (
	"math"
	"slices"
)

const (
	sharedBank           = "shared_bank_reference"
	sharedAddress        = "shared_physical_address"
	repeatDirector       = "repeat_debtor_director"
	disqualifiedDirector = "disqualified_director"
	youngOwner           = "young_owner"
	flaggedOwner         = "high_risk_owner"
	rapidEntry           = "rapid_vat_entry"
)

// RiskScoring defines additive weights, with each factor counted once per revision.
type RiskScoring struct {
	TrustedTrader map[string]int `json:"trustedTrader"`
	Medium        int            `json:"medium"`
	High          int            `json:"high"`
	RepeatDebtors int            `json:"repeatDebtors"`
	YoungUnder    int            `json:"youngUnder"`
	EntryDays     int            `json:"entryDays"`
	RefundSectors []string       `json:"refundSectors"`
	Weights       map[string]int `json:"weights"`
}

func (p *Pack) checkRiskScoring() error {
	r := p.Risk.Scoring
	if r.Medium <= 0 || r.High <= r.Medium || r.RepeatDebtors <= 1 || r.YoungUnder <= 0 || r.EntryDays <= 0 || len(r.RefundSectors) == 0 {
		return invalid("risk.scoring", reasonImpossibleRange)
	}
	if err := checkFollowUpSectors(p, r.RefundSectors); err != nil {
		return invalid("risk.scoring.refundSectors", "unknown or duplicate sector")
	}
	factors := []string{sharedBank, sharedAddress, repeatDirector, disqualifiedDirector, youngOwner, flaggedOwner, rapidEntry, ReasonNewImporterExpectedRefund, ReasonPossibleShellCompany}
	total := 0
	for _, factor := range factors {
		w := r.Weights[factor]
		if w <= 0 || w > math.MaxInt32-total {
			return invalid("risk.scoring.weights", reasonImpossibleRange)
		}
		total += w
	}
	if len(r.Weights) != len(factors) || total < r.High {
		return invalid("risk.scoring", reasonImpossibleRange)
	}
	return nil
}

// EntryFacts contains only confirmed links and active qualifying interests.
type EntryFacts struct {
	RiskFacts
	SharedBank, SharedAddress, VAT bool
	Sector                         string
	Disqualified, HighRiskOwner    bool
	MaxLiquidatedDebtors           int
	YoungestBirthDate              string
}

// Contribution preserves the observed value and pack weight of one matched rule.
type Contribution struct {
	Factor string `json:"factor"`
	Value  int    `json:"value"`
	Weight int    `json:"weight"`
}

// RiskScore is the protected decision for a single assessment.
type RiskScore struct {
	Tier          string
	Total         int
	Contributions []Contribution
}

// ScoreEntry combines the existing trade rules with protected registration facts.
// Values are counts, completed years, elapsed days or 1 for a matched flag.
func (p *Pack) ScoreEntry(f EntryFacts) RiskScore {
	r := p.Risk.Scoring
	score := RiskScore{Tier: "LOW", Contributions: []Contribution{}}
	add := func(factor string, value int, matched bool) {
		if matched {
			w := r.Weights[factor]
			score.Total += w
			score.Contributions = append(score.Contributions, Contribution{factor, value, w})
		}
	}
	for _, reason := range p.EvaluateRisk(f.RiskFacts).Reasons {
		add(reason, 1, true)
	}
	add(sharedBank, 1, f.SharedBank)
	add(sharedAddress, 1, f.SharedAddress)
	add(disqualifiedDirector, 1, f.Disqualified)
	add(repeatDirector, f.MaxLiquidatedDebtors, f.MaxLiquidatedDebtors >= r.RepeatDebtors)
	add(flaggedOwner, 1, f.HighRiskOwner)
	age, known := ownerAge(f.YoungestBirthDate, f.AssessedOn)
	add(youngOwner, age, known && age < r.YoungUnder)
	days, rapid := r.rapidVATEntry(f)
	add(rapidEntry, days, rapid)
	switch {
	case score.Total >= r.High:
		score.Tier = "HIGH"
	case score.Total >= r.Medium:
		score.Tier = "MEDIUM"
	}
	return score
}

func ownerAge(birth, day string) (int, bool) {
	born, ok := parseRiskDate(birth)
	today, valid := parseRiskDate(day)
	if !ok || !valid || born.After(today) {
		return 0, false
	}
	age := today.Year() - born.Year()
	if born.AddDate(age, 0, 0).After(today) {
		age--
	}
	return age, true
}

func (r RiskScoring) rapidVATEntry(f EntryFacts) (int, bool) {
	if !f.VAT || !slices.Contains(r.RefundSectors, f.Sector) {
		return 0, false
	}
	start, ok := parseRiskDate(f.IncorporationDate)
	today, valid := parseRiskDate(f.AssessedOn)
	days := riskDayDifference(start, today)
	return days, ok && valid && days >= 0 && days < r.EntryDays
}
