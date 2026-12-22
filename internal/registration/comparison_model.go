package registration

import (
	"fmt"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/duplicate"
)

func registrationGuidance(status string) string {
	switch status {
	case TaxpayerStatusActive:
		return "Check whether the applicant is already registered."
	case TaxpayerStatusSuspended, TaxpayerStatusDormant:
		return "Review the existing registration for reactivation."
	case TaxpayerStatusDeceased, TaxpayerStatusDeregistered, TaxpayerStatusMerged:
		return "Consult the terminal record and its history."
	default:
		return "Review the matching application."
	}
}

func highlight(left, right string) string {
	switch {
	case left == "" || right == "":
		return "missing"
	case left == right:
		return "equal"
	default:
		return "different"
	}
}

func addComparison(c *duplicate.Candidate, a duplicate.Subject, b comparisonRecord, controller bool) {
	if controller {
		c.RegistrationStatus = b.status
		c.TaxpayerReference = b.taxpayer
		c.NextStep = registrationGuidance(b.status)
	}
	for i, f := range c.FieldScores {
		c.FieldScores[i].Highlight = highlight(f.ApplicationValue, f.CandidateValue)
	}
	add := func(field, left, right string, key bool) {
		if left == "" && right == "" {
			return
		}
		mark := highlight(left, right)
		if key && c.Criterion == duplicate.CriterionExactIdentity {
			mark = "exact_conflict"
		}
		c.Comparison = append(c.Comparison, duplicate.ComparisonField{Field: field, ApplicationValue: left, CandidateValue: right, Highlight: mark})
	}
	add("official_name", a.OfficialName, b.OfficialName, false)
	add("trading_name", a.TradingName, b.TradingName, false)
	for i := range max(len(a.TradingNames), len(b.TradingNames)) {
		add(fmt.Sprintf("trading_names/%d", i), aliasAt(a.TradingNames, i), aliasAt(b.TradingNames, i), false)
	}
	add("birth_date", a.BirthDate, b.BirthDate, false)
	add("gender", a.Gender, b.Gender, false)
	add("issuer", a.Issuer, b.Issuer, true)
	if a.Kind == duplicate.KindOrganisation {
		add(duplicate.CompanyDocumentKind, a.Number, b.Number, true)
	} else {
		add("document_kind", a.DocumentKind, b.DocumentKind, true)
		add("document_number", a.Number, b.Number, true)
	}
	add("trade_number", a.TradeNumber, b.TradeNumber, false)
	add("locality", a.Locality, b.Locality, false)
}

func aliasAt(names []string, index int) string {
	if index >= len(names) {
		return ""
	}
	return strings.TrimSpace(names[index])
}
