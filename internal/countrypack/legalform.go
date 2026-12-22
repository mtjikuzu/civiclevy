package countrypack

import (
	"slices"
	"sort"
)

// LegalFormWildcard matches every legal form code in a transition rule.
const LegalFormWildcard = "*"

// LegalFormTransition is one cell of the pack's legal-form transition matrix.
// From and To name legal form codes or LegalFormWildcard. Allowed reports
// whether the transition is permitted; Rule names the pack rule that decides
// it and is reported with the outcome.
type LegalFormTransition struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Allowed bool   `json:"allowed"`
	Rule    string `json:"rule,omitempty"`
}

// LegalFormTransitionDecision is the explainable result of evaluating one
// legal-form transition against the pack matrix.
type LegalFormTransitionDecision struct {
	From        string
	To          string
	Allowed     bool
	Rule        string
	PackVersion string
}

// FindSubtype returns the configured subtype named by code.
func (p *Pack) FindSubtype(code string) (Subtype, bool) {
	for _, subtype := range p.Subtypes {
		if subtype.Code == code {
			return subtype, true
		}
	}
	return Subtype{}, false
}

// LegalFormISOCode returns the configured ISO 20275 mapping for a legal form.
// The second result is false when the legal form is absent.
func (p *Pack) LegalFormISOCode(code string) (string, bool) {
	for _, form := range p.LegalForms {
		if form.Code == code {
			return form.ISO20275, true
		}
	}
	return "", false
}

// EvaluateLegalFormTransition applies the pack transition matrix to a move
// from one legal form to another. An exact cell takes precedence over a
// wildcard cell; a transition with no listed cell is allowed by default. A
// no-op transition is always allowed.
func (p *Pack) EvaluateLegalFormTransition(from, to string) LegalFormTransitionDecision {
	decision := LegalFormTransitionDecision{
		From:        from,
		To:          to,
		Allowed:     true,
		Rule:        defaultLegalFormRule(from, to),
		PackVersion: p.Edition,
	}
	if from == to {
		return decision
	}
	candidates := [][2]string{
		{from, to},
		{from, LegalFormWildcard},
		{LegalFormWildcard, to},
		{LegalFormWildcard, LegalFormWildcard},
	}
	for _, candidate := range candidates {
		for _, rule := range p.LegalFormTransitions {
			if rule.From != candidate[0] || rule.To != candidate[1] {
				continue
			}
			decision.Allowed = rule.Allowed
			if rule.Rule != "" {
				decision.Rule = rule.Rule
			}
			return decision
		}
	}
	return decision
}

func defaultLegalFormRule(from, to string) string {
	return "legal_form.transition." + from + "." + to
}

// TaxTypeAllowedForLegalForm reports whether an enabled tax type remains valid
// when the party holds the target legal form. A tax type with no legal-form
// restriction, or a code absent from the pack catalogue, is not invalidated.
func (p *Pack) TaxTypeAllowedForLegalForm(code, legalForm string) bool {
	for _, t := range p.Taxes.Types {
		if t.Code != code {
			continue
		}
		if len(t.LegalForms) == 0 {
			return true
		}
		for _, form := range t.LegalForms {
			if form == legalForm {
				return true
			}
		}
		return false
	}
	return true
}

// InvalidatedTaxTypes returns the sorted subset of openTypes the pack no
// longer allows under targetLegalForm.
func (p *Pack) InvalidatedTaxTypes(openTypes []string, targetLegalForm string) []string {
	out := make([]string, 0)
	for _, code := range openTypes {
		if !p.TaxTypeAllowedForLegalForm(code, targetLegalForm) {
			out = append(out, code)
		}
	}
	sort.Strings(out)
	return out
}

func (p *Pack) checkLegalFormRules() error {
	forms := legalFormSet(p.LegalForms)
	if err := checkLegalFormTransitions(p.LegalFormTransitions, forms); err != nil {
		return err
	}
	if err := checkLegalFormISOCodes(p.LegalForms); err != nil {
		return err
	}
	return checkTaxTypeLegalForms(p.Taxes.Types, forms)
}

func checkLegalFormISOCodes(legalForms []LegalForm) error {
	for _, form := range legalForms {
		if !validISOCode(form.ISO20275) {
			return invalid("legalForms", "invalid ISO 20275 code")
		}
	}
	return nil
}

func validISOCode(code string) bool {
	if code == "" {
		return true
	}
	if len(code) != 4 {
		return false
	}
	for i := 0; i < len(code); i++ {
		c := code[i]
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

var subtypeRequiredFields = map[string]bool{
	"/profile/accreditation_number":      true,
	"/profile/accreditation_valid_from":  true,
	"/profile/accreditation_valid_until": true,
	"/profile/exemption_scope":           true,
	"/profile/given_names":               true,
	"/profile/family_name":               true,
	"/profile/birth_date":                true,
	"/profile/nationality":               true,
	"/profile/registered_name":           true,
	"/profile/trading_name":              true,
	"/profile/legal_form":                true,
	"/profile/incorporation_country":     true,
	"/profile/company_number":            true,
	"/profile/incorporation_date":        true,
	"/profile/financial_year_end":        true,
	"/profile/trustee":                   true,
	"/profile/beneficiary":               true,
}

func (p *Pack) checkSubtypes() error {
	forms := legalFormSet(p.LegalForms)
	kinds := map[string]bool{}
	for _, subtype := range p.Subtypes {
		kinds[subtype.Kind] = true
		if err := p.checkMandatoryTypes(subtype); err != nil {
			return err
		}
		if err := p.checkNationalityRules(subtype); err != nil {
			return err
		}
		if err := checkSubtypeDefinition(subtype, forms); err != nil {
			return err
		}
	}
	for kind, required := range p.RequireSubtype {
		if kind != PartyKindIndividual && kind != PartyKindOrganisation || required && !kinds[kind] {
			return invalid("requireSubtype", "unknown kind or no configured subtypes")
		}
	}
	return nil
}

func (p *Pack) checkNationalityRules(s Subtype) error {
	if !s.RequireArrival && s.DocumentKinds == nil {
		return nil
	}
	if s.Kind != PartyKindIndividual || !slices.Contains(s.RequiredFields, "/profile/nationality") {
		return invalid("subtypes", "nationality rules require an individual and mandatory nationality")
	}
	if s.DocumentKinds == nil {
		return nil
	}
	return p.checkNationalityDocuments(s.DocumentKinds)
}

func (p *Pack) checkNationalityDocuments(documents map[string][]string) error {
	if len(documents) != len(p.Jurisdictions) {
		return invalid("subtypes", "document rules must cover all nationalities")
	}
	for _, j := range p.Jurisdictions {
		kinds := documents[j.Code]
		if len(kinds) == 0 {
			return invalid("subtypes", "missing document kinds for nationality")
		}
		if err := unique("subtypes", kinds, func(code string) string { return code }); err != nil {
			return err
		}
		for _, code := range kinds {
			if !slices.ContainsFunc(p.Identity.DocumentKinds, func(d DocumentKind) bool { return d.Code == code }) {
				return invalid("subtypes", "unknown document kind")
			}
		}
	}
	return nil
}

func checkSubtypeDefinition(subtype Subtype, forms map[string]bool) error {
	if err := checkSubtypeBasics(subtype); err != nil {
		return err
	}
	if err := checkSubtypeLegalForm(subtype, forms); err != nil {
		return err
	}
	return checkSubtypeRequiredFields(subtype)
}

func checkSubtypeBasics(subtype Subtype) error {
	if subtype.AllowsMinors && subtype.Kind != PartyKindIndividual {
		return invalid("subtypes.allowsMinors", "only individual subtypes can allow minors")
	}
	if subtype.Label == "" {
		return invalid("subtypes", "missing label")
	}
	if subtype.Kind != PartyKindIndividual && subtype.Kind != PartyKindOrganisation {
		return invalid("subtypes", "unknown party kind")
	}
	if subtype.ResidenceStatus != "" && subtype.ResidenceStatus != "resident" && subtype.ResidenceStatus != "non_resident" {
		return invalid("subtypes", "unknown residence status")
	}
	if subtype.Kind == PartyKindOrganisation && subtype.LegalForm == "" {
		return invalid("subtypes", "missing legal form")
	}
	return nil
}

func checkSubtypeLegalForm(subtype Subtype, forms map[string]bool) error {
	if subtype.LegalForm == "" {
		return nil
	}
	if subtype.Kind != PartyKindOrganisation {
		return invalid("subtypes", "legal form on individual subtype")
	}
	if !forms[subtype.LegalForm] {
		return invalid("subtypes", "unknown legal form")
	}
	return nil
}

func checkSubtypeRequiredFields(subtype Subtype) error {
	seen := map[string]bool{}
	for _, pointer := range subtype.RequiredFields {
		if !subtypeRequiredFields[pointer] {
			return invalid("subtypes", "unknown required field")
		}
		if seen[pointer] {
			return invalid("subtypes", "duplicate required field")
		}
		seen[pointer] = true
	}
	return nil
}

func legalFormSet(legalForms []LegalForm) map[string]bool {
	forms := make(map[string]bool, len(legalForms))
	for _, form := range legalForms {
		forms[form.Code] = true
	}
	return forms
}

func checkLegalFormTransitions(rules []LegalFormTransition, forms map[string]bool) error {
	seen := make(map[string]bool, len(rules))
	for _, rule := range rules {
		if err := validateLegalFormTransition(rule, forms, seen); err != nil {
			return err
		}
	}
	return nil
}

func validateLegalFormTransition(rule LegalFormTransition, forms, seen map[string]bool) error {
	if rule.From == "" || rule.To == "" {
		return invalid("legalFormTransitions", "missing legal form")
	}
	if rule.From != LegalFormWildcard && !forms[rule.From] {
		return invalid("legalFormTransitions", "unknown source legal form")
	}
	if rule.To != LegalFormWildcard && !forms[rule.To] {
		return invalid("legalFormTransitions", "unknown target legal form")
	}
	key := rule.From + "\x00" + rule.To
	if seen[key] {
		return invalid("legalFormTransitions", "duplicate transition")
	}
	seen[key] = true
	return nil
}

func checkTaxTypeLegalForms(taxTypes []TaxType, forms map[string]bool) error {
	for _, taxType := range taxTypes {
		for _, form := range taxType.LegalForms {
			if !forms[form] {
				return invalid("taxes.types", "unknown legal form restriction")
			}
		}
	}
	return nil
}
