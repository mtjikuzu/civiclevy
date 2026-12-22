package countrypack

import (
	"slices"
	"strings"
	"time"
)

// RegistrationDetails contains the applicant's declaration. Derived flags
// and the target subtype are never accepted as input.
type RegistrationDetails struct {
	Category          string   `json:"category,omitempty"`
	IncomeSources     []string `json:"income_sources,omitempty"`
	Licence           string   `json:"licence,omitempty"`
	HeadOfficeCountry string   `json:"head_office_country,omitempty"`
	ExemptionEvidence string   `json:"exemption_evidence,omitempty"`
	PartnerCount      *int     `json:"partner_count,omitempty"`
	Total             *int     `json:"total,omitempty"`
	Permanent         *int     `json:"permanent,omitempty"`
	Temporary         *int     `json:"temporary,omitempty"`
	PayDay            *int     `json:"pay_day,omitempty"`
}

// IncomeCategory defines corporate evidence or a personal subtype and the resulting flags.
type IncomeCategory struct {
	Subtype           string `json:"subtype,omitempty"`
	LegalForm         string `json:"legalForm,omitempty"`
	RequireLicence    bool   `json:"requireLicence,omitempty"`
	RequireHeadOffice bool   `json:"requireHeadOffice,omitempty"`
	MinimumPartners   *int   `json:"minimumPartners,omitempty"`
	Provisional       bool   `json:"provisional,omitempty"`
	Dormant           bool   `json:"dormant,omitempty"`
	Exempt            bool   `json:"exempt,omitempty"`
}

// IncomeRules lists allowed declarations for an income tax type.
type IncomeRules struct {
	Sources    []string                  `json:"sources"`
	Categories map[string]IncomeCategory `json:"categories"`
}

// PayrollRules bounds the monthly pay day, inclusively.
type PayrollRules struct {
	FirstPayDay int `json:"firstPayDay"`
	LastPayDay  int `json:"lastPayDay"`
}

func (t TaxType) checkDetails(p *Pack) error {
	if t.Payroll != nil && (t.Eligibility != TaxTypePAYE || !t.Payroll.valid()) {
		return invalid(settingTaxTypes, "invalid payroll pay day range or eligibility")
	}
	r := t.Income
	if r == nil {
		return nil
	}
	if t.Eligibility != TaxTypeIncome || len(r.Categories) == 0 || len(r.Sources) == 0 {
		return invalid(settingTaxTypes, "invalid income policy")
	}
	for i, code := range r.Sources {
		if !validDetailCode(code) || slices.Contains(r.Sources[:i], code) {
			return invalid(settingTaxTypes, "invalid income source")
		}
	}
	forms := map[string]bool{}
	for code, c := range r.Categories {
		if !validDetailCode(code) || !c.valid(p, forms) {
			return invalid(settingTaxTypes, "invalid income category")
		}
		forms[c.LegalForm] = true
	}
	return nil
}

func validDetailCode(code string) bool { return code != "" && strings.TrimSpace(code) == code }

func (c IncomeCategory) valid(p *Pack, forms map[string]bool) bool {
	if c.Subtype != "" {
		sub, ok := p.FindSubtype(c.Subtype)
		return ok && sub.Kind == "individual" && !sub.Immutable && c.LegalForm == "" && c.MinimumPartners == nil && !c.RequireLicence && !c.RequireHeadOffice && !c.Exempt
	}
	if c.LegalForm != "" {
		if _, ok := p.LegalFormISOCode(c.LegalForm); !ok || forms[c.LegalForm] {
			return false
		}
	}
	return c.MinimumPartners == nil || *c.MinimumPartners > 0
}

// Category resolves the pack decision for both eligibility and persistence.
func (t TaxType) Category(d *RegistrationDetails) IncomeCategory {
	if t.Income != nil && d != nil {
		return t.Income.Categories[d.Category]
	}
	return IncomeCategory{}
}

func (r PayrollRules) valid() bool {
	lastJanuaryDay := time.Date(1, time.February, 0, 0, 0, 0, 0, time.UTC).Day()
	return r.FirstPayDay > 0 && r.FirstPayDay <= r.LastPayDay && r.LastPayDay <= lastJanuaryDay
}
