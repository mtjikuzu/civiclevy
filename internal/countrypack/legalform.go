package countrypack

import "sort"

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
	return checkTaxTypeLegalForms(p.Taxes.Types, forms)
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
