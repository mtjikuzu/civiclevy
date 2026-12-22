package party

import (
	"slices"
	"strconv"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const incomeCategoryPointer = "/category"

func taxDetailIssues(profile Profile, choices []countrypack.TaxChoice, pack *countrypack.Pack) issueList {
	var issues issueList
	for i, choice := range choices {
		tax, ok := pack.TaxDefinition(choice.Type)
		if !ok {
			continue
		}
		base := selectionPointerPrefix + strconv.Itoa(i) + "/details"
		d := choice.Details
		switch {
		case tax.Income != nil:
			issues.checkIncome(base, profile, d, tax.Income, pack)
		case d == nil: // Existing selections can omit the declaration.
			continue
		case tax.Payroll != nil:
			issues.checkPayroll(base, d, tax.Payroll)
		default:
			issues.add(base, "not_allowed", "details are not supported for this tax type")
		}
	}
	return issues
}

func (issues *issueList) checkPayroll(base string, d *countrypack.RegistrationDetails, r *countrypack.PayrollRules) {
	if d.Category != "" || d.IncomeSources != nil || corporateFields(d) {
		issues.add(base, "not_allowed", "income fields do not apply to payroll")
	}
	if d.Total == nil || d.Permanent == nil || d.Temporary == nil {
		issues.add(base, "missing", "total, permanent and temporary headcounts are required")
	} else if *d.Total < 0 || *d.Permanent < 0 || *d.Temporary < 0 || *d.Permanent > *d.Total-*d.Temporary {
		issues.add(base+"/total", "invalid_headcount", "headcounts must be non-negative and staff cannot exceed the total")
	}
	if d.PayDay == nil || *d.PayDay < r.FirstPayDay || *d.PayDay > r.LastPayDay {
		issues.add(base+"/pay_day", "invalid_pay_day", "pay day must be in the configured range")
	}
}

func corporateFields(d *countrypack.RegistrationDetails) bool {
	return d.Licence != "" || d.HeadOfficeCountry != "" || d.ExemptionEvidence != "" || d.PartnerCount != nil
}

func (issues *issueList) checkIncome(base string, profile Profile, d *countrypack.RegistrationDetails, r *countrypack.IncomeRules, p *countrypack.Pack) {
	form := profileString(profile.LegalForm)
	for code, rule := range r.Categories {
		if rule.LegalForm != "" && rule.LegalForm == form && (d == nil || code != d.Category) {
			issues.add(base+incomeCategoryPointer, "required_category", "income category must match the legal form")
			return
		}
	}
	if d == nil {
		return
	}
	if payrollFields(d) {
		issues.add(base, "not_allowed", "payroll fields do not apply to income")
	}
	c, ok := r.Categories[d.Category]
	if !ok || (c.Subtype != "") != (profile.GivenNames != nil && profile.LegalForm == nil) || (c.LegalForm != "" && c.LegalForm != form) {
		issues.add(base+incomeCategoryPointer, "invalid_category", "choose an income category for this taxpayer")
		return
	}
	if c.Subtype != "" {
		issues.checkPersonal(base, d, profile, c.Subtype, r.Sources, p)
		return
	}
	issues.checkCorporate(base, d, c, p)
}

func (issues *issueList) checkPersonal(base string, d *countrypack.RegistrationDetails, profile Profile, subtype string, sources []string, p *countrypack.Pack) {
	proposed := profile
	proposed.Subtype = &subtype
	sub, _ := p.FindSubtype(subtype)
	if !SubtypeTransition(profile, proposed, p).Allowed || sub.ResidenceStatus != "" && sub.ResidenceStatus != profileString(profile.ResidenceStatus) {
		issues.add(base+incomeCategoryPointer, "invalid_subtype", "category is incompatible with this profile")
	}
	if corporateFields(d) {
		issues.add(base, "not_allowed", "corporate fields do not apply to personal income")
	}
	if len(d.IncomeSources) == 0 {
		issues.add(base+"/income_sources", "missing", "declare income sources")
	}
	for i, source := range d.IncomeSources {
		if !slices.Contains(sources, source) || slices.Contains(d.IncomeSources[:i], source) {
			issues.add(base+"/income_sources/"+strconv.Itoa(i), "invalid_source", "choose a distinct configured income source")
		}
	}
}

func (issues *issueList) checkCorporate(base string, d *countrypack.RegistrationDetails, c countrypack.IncomeCategory, p *countrypack.Pack) {
	if d.IncomeSources != nil {
		issues.add(base+"/income_sources", "not_allowed", "sources apply to personal income only")
	}
	if c.RequireLicence != (d.Licence != "") || d.Licence != strings.TrimSpace(d.Licence) {
		issues.add(base+"/licence", "invalid_licence", "licence must match category requirements")
	}
	if c.Exempt != (d.ExemptionEvidence != "") || d.ExemptionEvidence != strings.TrimSpace(d.ExemptionEvidence) {
		issues.add(base+"/exemption_evidence", "invalid_evidence", "evidence must match exemption requirements")
	}
	if c.RequireHeadOffice != (d.HeadOfficeCountry != "") || d.HeadOfficeCountry != "" && !knownOfficeCountry(p, d.HeadOfficeCountry) {
		issues.add(base+"/head_office_country", "invalid_country", "head office must match category and country rules")
	}
	if !validPartnerCount(d.PartnerCount, c.MinimumPartners) {
		issues.add(base+"/partner_count", "invalid_partner_count", "partner count must meet category requirements")
	}
}

func knownOfficeCountry(p *countrypack.Pack, code string) bool {
	return slices.Contains(p.ResidencyCountries, code) || slices.ContainsFunc(p.Jurisdictions, func(j countrypack.Jurisdiction) bool { return j.Code == code })
}

func payrollFields(d *countrypack.RegistrationDetails) bool {
	return d.Total != nil || d.Permanent != nil || d.Temporary != nil || d.PayDay != nil
}

func validPartnerCount(count, minimum *int) bool {
	if minimum == nil {
		return count == nil
	}
	return count != nil && *count >= *minimum
}
