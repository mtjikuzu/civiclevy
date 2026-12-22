package countrypack

import (
	"sort"
	"strings"
)

// Default profile field paths used by follow-up evaluation when a pack omits
// an explicit path.
const (
	FieldProfileFinancialYearEnd = "/profile/financial_year_end"
	FieldProfilePrimarySector    = "/profile/primary_sector"
)

// ProfileFollowUpRules configures follow-up work implied by approved profile
// edits. Empty designation lists mean the pack designates no large-taxpayer
// sectors and no certificate-printed fields.
type ProfileFollowUpRules struct {
	StandardYearMonths    int      `json:"standardYearMonths"`
	MaxTransitionalMonths int      `json:"maxTransitionalMonths"`
	FinancialYearEndField string   `json:"financialYearEndField,omitempty"`
	PrimarySectorField    string   `json:"primarySectorField,omitempty"`
	LargeTaxpayerSectors  []string `json:"largeTaxpayerSectors,omitempty"`
	LargeTaxpayerOffice   string   `json:"largeTaxpayerOffice,omitempty"`
	LargeTaxpayerSegment  string   `json:"largeTaxpayerSegment,omitempty"`
	CertificateFields     []string `json:"certificateFields,omitempty"`
}

// ProfileFollowUpFacts are the approved differences evaluated against the
// pack's follow-up rules.
type ProfileFollowUpFacts struct {
	ChangedFields   []string
	PreviousYearEnd string
	NewYearEnd      string
	PreviousSector  string
	NewSector       string
}

// ProfileFollowUpDecision names every follow-up request implied by a set of
// approved differences and carries the values each request must preserve.
type ProfileFollowUpDecision struct {
	YearEndChange          bool
	PreviousYearEnd        string
	NewYearEnd             string
	SectorTransfer         bool
	PreviousSector         string
	NewSector              string
	CertificateReplacement bool
	CertificateFields      []string
}

// FinancialYearEndField returns the configured financial year-end field path
// or the documented default.
func (p *Pack) FinancialYearEndField() string {
	if p != nil && strings.TrimSpace(p.ProfileFollowUp.FinancialYearEndField) != "" {
		return p.ProfileFollowUp.FinancialYearEndField
	}
	return FieldProfileFinancialYearEnd
}

// PrimarySectorField returns the configured primary-sector field path or the
// documented default.
func (p *Pack) PrimarySectorField() string {
	if p != nil && strings.TrimSpace(p.ProfileFollowUp.PrimarySectorField) != "" {
		return p.ProfileFollowUp.PrimarySectorField
	}
	return FieldProfilePrimarySector
}

// LargeTaxpayerOfficeCode returns the configured office receiving automatic
// large-taxpayer promotion cases, or the empty string when none is configured.
func (p *Pack) LargeTaxpayerOfficeCode() string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(p.ProfileFollowUp.LargeTaxpayerOffice)
}

// LargeTaxpayerSegmentCode returns the configured target segment for automatic
// large-taxpayer promotion cases, or the empty string when none is configured.
func (p *Pack) LargeTaxpayerSegmentCode() string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(p.ProfileFollowUp.LargeTaxpayerSegment)
}

// LargeTaxpayerSector reports whether the pack designates code as a
// large-taxpayer sector.
func (p *Pack) LargeTaxpayerSector(code string) bool {
	if p == nil || code == "" {
		return false
	}
	for _, sector := range p.ProfileFollowUp.LargeTaxpayerSectors {
		if sector == code {
			return true
		}
	}
	return false
}

// EvaluateProfileFollowUps applies the pack's follow-up rules to the approved
// profile differences. It never uses hard-coded sector or field lists.
func (p *Pack) EvaluateProfileFollowUps(facts ProfileFollowUpFacts) ProfileFollowUpDecision {
	if p == nil {
		return ProfileFollowUpDecision{}
	}
	decision := ProfileFollowUpDecision{}
	if facts.PreviousYearEnd != facts.NewYearEnd && facts.NewYearEnd != "" &&
		changedPath(facts.ChangedFields, p.FinancialYearEndField()) {
		decision.YearEndChange = true
		decision.PreviousYearEnd = facts.PreviousYearEnd
		decision.NewYearEnd = facts.NewYearEnd
	}
	if facts.PreviousSector != facts.NewSector && facts.NewSector != "" &&
		changedPath(facts.ChangedFields, p.PrimarySectorField()) &&
		p.LargeTaxpayerSector(facts.NewSector) {
		decision.SectorTransfer = true
		decision.PreviousSector = facts.PreviousSector
		decision.NewSector = facts.NewSector
	}
	affected := map[string]struct{}{}
	for _, change := range facts.ChangedFields {
		for _, rule := range p.ProfileFollowUp.CertificateFields {
			if pathCovers(rule, change) {
				affected[change] = struct{}{}
				break
			}
		}
	}
	if len(affected) > 0 {
		decision.CertificateReplacement = true
		decision.CertificateFields = make([]string, 0, len(affected))
		for field := range affected {
			decision.CertificateFields = append(decision.CertificateFields, field)
		}
		sort.Strings(decision.CertificateFields)
	}
	return decision
}

func changedPath(paths []string, want string) bool {
	for _, path := range paths {
		if pathCovers(want, path) {
			return true
		}
	}
	return false
}
