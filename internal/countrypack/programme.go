package countrypack

import (
	"regexp"
	"slices"
	"time"
)

// ProgrammePolicy names the checks and attachment slots for one programme.
type ProgrammePolicy struct {
	Checklist     []string `json:"checklist"`
	Evidence      []string `json:"evidence"`
	Conflicts     []string `json:"conflicts"`
	ValidityYears int      `json:"validityYears"`
}

var evidenceSlot = regexp.MustCompile("^[a-zA-Z0-9]+$")

func (p *Pack) checkProgrammes() error {
	until, _ := time.Parse(time.DateOnly, p.ValidUntil)
	for code, rule := range p.Programmes {
		if !lowerCodePattern.MatchString(code) || rule.ValidityYears <= 0 || rule.ValidityYears > 9999-until.Year() {
			return invalid("programmes", "invalid code or validity")
		}
		if !validProgrammeItems(rule.Checklist, lowerCodePattern) || !validProgrammeItems(rule.Evidence, evidenceSlot) {
			return invalid("programmes", "expected unique checklist and evidence codes")
		}
		if err := p.checkProgrammeReferences(code, rule); err != nil {
			return err
		}
	}
	return nil
}

func validProgrammeItems(items []string, pattern *regexp.Regexp) bool {
	seen := map[string]bool{}
	for _, item := range items {
		if seen[item] || !pattern.MatchString(item) {
			return false
		}
		seen[item] = true
	}
	return len(items) > 0
}

func (p *Pack) checkProgrammeReferences(code string, rule ProgrammePolicy) error {
	token := p.Identity.EvidenceToken
	for _, slot := range rule.Evidence {
		if len(slot) < token.MinLength || len(slot) > token.MaxLength {
			return invalid("programmes.evidence", "invalid attachment reference length")
		}
	}
	if rule.Conflicts == nil || len(rule.Conflicts) > 0 && !validProgrammeItems(rule.Conflicts, lowerCodePattern) {
		return invalid("programmes.conflicts", "expected a list of unique programmes")
	}
	for _, other := range rule.Conflicts {
		if code == other || !slices.Contains(p.Programmes[other].Conflicts, code) {
			return invalid("programmes.conflicts", "conflicts must name distinct programmes and be reciprocal")
		}
	}
	return nil
}
