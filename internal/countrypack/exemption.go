package countrypack

// AccreditationPolicy configures the pack exemptions for one accredited subtype.
// ExemptionScopes lists the permitted scope codes and ExemptTaxTypes lists the
// tax types whose ordinary filing signal is suppressed while the accreditation
// is valid.
type AccreditationPolicy struct {
	RefundCeiling   string   `json:"refundCeiling,omitempty"`
	Subtype         string   `json:"subtype"`
	ExemptionScopes []string `json:"exemptionScopes"`
	ExemptTaxTypes  []string `json:"exemptTaxTypes"`
}

// FindAccreditation returns the pack exemption policy for a subtype.
func (p *Pack) FindAccreditation(subtype string) (AccreditationPolicy, bool) {
	if p == nil {
		return AccreditationPolicy{}, false
	}
	for _, policy := range p.Accreditations {
		if policy.Subtype == subtype {
			return policy, true
		}
	}
	return AccreditationPolicy{}, false
}

// ScopeAllowed reports whether the scope code is configured for the policy.
func (a AccreditationPolicy) ScopeAllowed(scope string) bool {
	for _, allowed := range a.ExemptionScopes {
		if allowed == scope {
			return true
		}
	}
	return false
}

// TaxTypeExempt reports whether the tax type is exempt under the policy.
func (a AccreditationPolicy) TaxTypeExempt(taxType string) bool {
	for _, code := range a.ExemptTaxTypes {
		if code == taxType {
			return true
		}
	}
	return false
}

func (p *Pack) checkAccreditations() error {
	if err := unique("accreditations", p.Accreditations, func(a AccreditationPolicy) string { return a.Subtype }); err != nil {
		return err
	}
	for _, policy := range p.Accreditations {
		switch policy.Subtype {
		case "diplomat", "mission", "international_organisation":
			amount, err := p.MoneyMinor(policy.RefundCeiling)
			if err != nil || amount <= 0 || !policy.ScopeAllowed("vat_refund") {
				return invalid("accreditations.refundCeiling", "expected a positive ceiling and VAT refund scope")
			}
		default:
			if policy.RefundCeiling != "" {
				return invalid("accreditations.refundCeiling", "ineligible subtype")
			}
		}
		if len(policy.ExemptionScopes) == 0 {
			return invalid("accreditations", "missing exemption scopes")
		}
		if len(policy.ExemptTaxTypes) == 0 {
			return invalid("accreditations", "missing exempt tax types")
		}
	}
	return nil
}
