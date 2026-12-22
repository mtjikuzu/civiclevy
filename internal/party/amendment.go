package party

import (
	"slices"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// PurposeProfileAmendment identifies an application that proposes changing an
// approved party profile. It uses the registration workflow without replacing
// the party identity or its taxpayer binding.
const PurposeProfileAmendment = "profile_amendment"

var amendmentEditableFields = map[string]struct{}{
	"addresses":                 {},
	"trading_names":             {},
	"branches":                  {},
	"ownership":                 {},
	"relationships":             {},
	"tax_residencies":           {},
	"crs_classification":        {},
	"contact":                   {},
	"economic_activity":         {},
	"primary_sector":            {},
	"secondary_sectors":         {},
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
	"marital_status":            {},
	"spouse_name":               {},
	"spouse_tin":                {},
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
	validateBranchChanges(base.Branches, proposed.Branches, &issues)
	for _, field := range changedProfileFields(base, proposed) {
		if _, allowed := amendmentEditableFields[field]; allowed {
			continue
		}
		issues.add("/profile/"+field, "not_allowed", "field cannot be changed by a profile amendment")
	}
	return issueSlice(issues)
}

// SubtypeTransition applies the subtype lock before the ordinary form matrix.
// A missing target subtype also matters, since it would drop the lock.
func SubtypeTransition(base, proposed Profile, pack *countrypack.Pack) countrypack.LegalFormTransitionDecision {
	if base.Subtype == nil {
		return countrypack.LegalFormTransitionDecision{Allowed: true}
	}
	from := *base.Subtype
	to := "natural_person"
	if proposed.Subtype != nil {
		to = *proposed.Subtype
	} else if proposed.LegalForm != nil {
		to = *proposed.LegalForm
	}
	sub, _ := pack.FindSubtype(from)
	changed := proposed.Subtype == nil || from != to
	if !changed && proposed.LegalForm != nil && sub.LegalForm != *proposed.LegalForm {
		to = *proposed.LegalForm
		changed = true
	}
	return countrypack.LegalFormTransitionDecision{From: from, To: to, Allowed: !sub.Immutable || !changed, Rule: "subtype." + from + ".immutable", PackVersion: pack.Edition}
}

func (s *Service) amendmentIssues(base, proposed Profile) []FieldIssue {
	if decision := SubtypeTransition(base, proposed, s.pack); !decision.Allowed {
		return []FieldIssue{{Pointer: pointerSubtype, Reason: "prohibited_legal_form_transition", Detail: decision.Rule + " requires closure and fresh registration"}}
	}
	return ValidateAmendmentProfile(base, proposed)
}

// TakeoverFields lists the identity fields frozen by succession approval.
func TakeoverFields() []string {
	return []string{"registered_name", "company_number", "legal_form"}
}

func validateTakeover(ref string, base, proposed Profile) error {
	issues := issueList{}
	locked := TakeoverFields()
	for _, field := range changedProfileFields(base, proposed) {
		if slices.Contains(locked, field) {
			issues.add("/profile/"+field, "identity_locked", "identity locked by succession "+ref)
		}
	}
	if len(issues) > 0 {
		return &ValidationError{Issues: issueSlice(issues)}
	}
	return nil
}
