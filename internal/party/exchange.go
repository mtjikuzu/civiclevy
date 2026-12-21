package party

import (
	"fmt"
	"slices"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// validateTaxResidencies checks each dated residency country, TIN and interval.
// A residency is valid only for an ISO alpha-2 country other than the
// home country, with a normalised TIN and an inclusive start before its
// exclusive end when one is given.
func validateTaxResidencies(p *Profile, pack *countrypack.Pack, out *issueList) {
	seen := map[string]bool{}
	for i := range p.TaxResidencies {
		validateTaxResidency(&p.TaxResidencies[i], i, pack, seen, out)
	}
}

func validateTaxResidency(r *TaxResidency, index int, pack *countrypack.Pack, seen map[string]bool, out *issueList) {
	base := fmt.Sprintf("/profile/tax_residencies/%d", index)
	r.Country = strings.TrimSpace(r.Country)
	validateResidencyCountry(r, base+"/country", pack, out)
	validateResidencyTIN(r, base+"/tin", out)
	validateResidencyInterval(r, base, out)
	key := r.Country + "|" + r.TIN + "|" + r.EffectiveStart
	if seen[key] {
		out.add(base, "duplicate", "tax residency is listed more than once")
	}
	seen[key] = true
}

func validateResidencyCountry(r *TaxResidency, pointer string, pack *countrypack.Pack, out *issueList) {
	if r.Country == "" {
		out.add(pointer, "missing", "residency country is required")
		return
	}
	for _, j := range pack.Jurisdictions {
		if j.Code == countryHome && (r.Country == countryHome || r.Country == j.CountryCode) {
			out.add(pointer, "not_allowed", "foreign residency must not be the home country")
			return
		}
	}
	if !slices.Contains(pack.ResidencyCountries, r.Country) {
		out.add(pointer, "unknown_code", "must be an ISO 3166-1 alpha-2 country code")
	}
}

func validateResidencyTIN(r *TaxResidency, pointer string, out *issueList) {
	if !checkText(&r.TIN, pointer, 40, true, out) {
		return
	}
	normalized, err := normalizeIdentifier(r.TIN)
	if err != nil {
		out.add(pointer, "invalid_format", "must contain letters, digits, spaces or hyphens only")
		return
	}
	r.TIN = normalized
}

func validateResidencyInterval(r *TaxResidency, base string, out *issueList) {
	if !validCalendarDate(r.EffectiveStart) {
		out.add(base+"/effective_start", "invalid_date", "must be a valid date in YYYY-MM-DD format")
	}
	if r.EffectiveEnd != "" && (!validCalendarDate(r.EffectiveEnd) || r.EffectiveEnd <= r.EffectiveStart) {
		out.add(base+"/effective_end", "invalid_date", "must be after effective_start")
	}
}

// validateCRSClassification accepts only codes configured by the pack and only
// for organisations.
func validateCRSClassification(p *Profile, kind string, pack *countrypack.Pack, out *issueList) {
	if p.CRSClassification == nil {
		return
	}
	pointer := "/profile/crs_classification"
	if !checkText(p.CRSClassification, pointer, 40, true, out) {
		return
	}
	if kind != kindOrganisation {
		out.add(pointer, "not_allowed", "field is not valid for an individual")
		return
	}
	for _, code := range pack.CRSClassifications {
		if code == *p.CRSClassification {
			return
		}
	}
	out.add(pointer, "unknown_code", "must be a configured CRS classification")
}
