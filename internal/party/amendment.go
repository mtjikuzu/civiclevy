package party

// PurposeProfileAmendment identifies an application that proposes changing an
// approved party profile. It uses the registration workflow without replacing
// the party identity or its taxpayer binding.
const PurposeProfileAmendment = "profile_amendment"

var amendmentEditableFields = map[string]struct{}{
	"addresses":                 {},
	"trading_names":             {},
	"branches":                  {},
	"relationships":             {},
	"tax_residencies":           {},
	"crs_classification":        {},
	"contact":                   {},
	"economic_activity":         {},
	"primary_sector":            {},
	"annual_turnover":           {},
	"employee_count":            {},
	"import_intent":             {},
	"export_intent":             {},
	"expected_refund":           {},
	"declared_net_assets":       {},
	"informal_activity":         {},
	"bank_reference":            {},
	"lei":                       {},
	"legal_form":                {},
	"financial_year_end":        {},
	"given_names":               {},
	"family_name":               {},
	"registered_name":           {},
	"correspondence_preference": {},
	"postal_preference":         {},
}

// ValidationPurpose maps an application purpose onto the validation path that
// governs its profile snapshot. Profile amendments keep the full-path rules.
func ValidationPurpose(purpose string) string {
	if purpose == PurposeProfileAmendment || purpose == PurposeConversion {
		return purposeFull
	}
	return purpose
}

// ValidateAmendmentProfile refuses changes to identity documents, residence,
// evidence or other immutable profile fields. Contact, address, economic and
// documented legal-name details may change through the profile amendment
// workflow.
func ValidateAmendmentProfile(base, proposed Profile) []FieldIssue {
	issues := issueList{}
	for _, field := range changedProfileFields(base, proposed) {
		if _, allowed := amendmentEditableFields[field]; allowed {
			continue
		}
		issues.add("/profile/"+field, "not_allowed", "field cannot be changed by a profile amendment")
	}
	return issueSlice(issues)
}
