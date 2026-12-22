package countrypack

import (
	"regexp"
	"slices"
	"strings"
)

// TaxDefinition returns an enabled account policy by its pack code.
func (p *Pack) TaxDefinition(code string) (TaxType, bool) {
	for _, t := range p.Taxes.Types {
		if t.Code == code {
			return t, true
		}
	}
	return TaxType{}, false
}

func (p *Pack) checkRefundTypes() error {
	const setting = "taxes.refundTypes"
	codes := p.Taxes.RefundTypes
	if codes == nil {
		return invalid(setting, "explicit list required")
	}
	for i, code := range codes {
		if !p.HasTaxType(code) {
			return invalid(setting, "unknown refund tax type")
		}
		if slices.Contains(codes[:i], code) {
			return invalid(setting, reasonDuplicateCode)
		}
	}
	return nil
}

var finPrefixPattern = regexp.MustCompile("^[A-Z][A-Z0-9]*$")

func (p *Pack) checkTaxPolicies() error {
	for _, t := range p.Taxes.Types {
		if strings.TrimSpace(t.Label) == "" || len(t.Code) > 40 || strings.TrimSpace(t.Code) != t.Code {
			return invalid(settingTaxTypes, "invalid tax code or label")
		}
		if t.IndividualOnly && len(t.LegalForms) > 0 {
			return invalid(settingTaxTypes, "individual account cannot require a legal form")
		}
		switch t.Eligibility {
		case TaxTypeIncome, TaxTypeVAT, TaxTypePAYE, TaxTypeCustomsExcise, GuardEconomicActivity:
		default:
			return invalid(settingTaxTypes, "unknown eligibility rule")
		}
		if err := t.checkDetails(p); err != nil {
			return err
		}
		if err := t.checkAccountPolicy(); err != nil {
			return err
		}
		if err := t.checkRelations(p); err != nil {
			return err
		}
	}
	return nil
}

func (t TaxType) checkAccountPolicy() error {
	if err := t.checkStartPolicy(); err != nil {
		return err
	}
	if t.FINPrefix != "" && !finPrefixPattern.MatchString(t.FINPrefix) {
		return invalid(settingTaxTypes, "invalid FIN prefix")
	}
	if t.BranchAccounts && (t.FINPrefix == "" || (t.Eligibility != TaxTypeVAT && t.Eligibility != TaxTypePAYE)) {
		return invalid(settingTaxTypes, "branch accounts require VAT or payroll eligibility and a FIN prefix")
	}
	return nil
}

func (t TaxType) checkRelations(p *Pack) error {
	if t.Prerequisites == nil || t.Companions == nil || t.IndependentMoves == nil {
		return invalid(settingTaxTypes, "missing tax policy list")
	}
	seen := map[string]bool{t.Code: true}
	for _, code := range slices.Concat(t.Prerequisites, t.Companions) {
		if seen[code] || !p.HasTaxType(code) {
			return invalid(settingTaxTypes, "invalid related tax type")
		}
		seen[code] = true
	}
	for i, move := range t.IndependentMoves {
		if !slices.Contains([]string{"suspended", "active", "closed"}, move) || slices.Contains(t.IndependentMoves[:i], move) {
			return invalid(settingTaxTypes, "invalid independent status move")
		}
	}
	return nil
}

// WithAvailableTypes includes active accounts and any live requests from
// the original batch when rechecking an individual registration.
func WithAvailableTypes(codes []string) EvalOption {
	return func(c *evalConfig) { c.availableTypes = codes }
}

// WithCataloguePreview evaluates offered types in isolation when no batch was requested.
func WithCataloguePreview(preview bool) EvalOption {
	return func(c *evalConfig) { c.preview = preview }
}

func (t TaxType) prerequisitesMet(cfg evalConfig, batch []TaxChoice) bool {
	for _, code := range t.Prerequisites {
		if slices.Contains(cfg.availableTypes, code) {
			continue
		}
		if cfg.preview || !slices.ContainsFunc(batch, func(choice TaxChoice) bool { return choice.Type == code }) {
			return false
		}
	}
	return true
}

// ForProfileAmendment leaves legal form checks to the transition guard,
// which considers open accounts instead of the original application history.
func ForProfileAmendment(c *evalConfig) { c.amendment = true }

// ReviewChain resolves an override before the request is submitted.
func (p *Pack) ReviewChain(t TaxType) []string {
	if t.ReviewChain != nil {
		return t.ReviewChain
	}
	return p.Taxes.DefaultReviewChain
}

func (p *Pack) checkReviewChain(chain []string) error {
	if len(chain) == 0 {
		return invalid(settingTaxTypes, "empty review chain")
	}
	for _, role := range chain {
		if (role != "checker" && role != supervisorRole) || !slices.ContainsFunc(p.Roles, func(r Role) bool { return r.Code == role }) {
			return invalid(settingTaxTypes, "invalid review role")
		}
	}
	return nil
}

func (p *Pack) checkReviewChains() error {
	if err := p.checkReviewChain(p.Taxes.DefaultReviewChain); err != nil {
		return err
	}
	for _, tax := range p.Taxes.Types {
		if err := p.checkReviewChain(p.ReviewChain(tax)); err != nil {
			return err
		}
	}
	return nil
}

func (p *Pack) checkMandatoryTypes(subtype Subtype) error {
	const setting = "subtypes.mandatoryTaxTypes"
	for i, code := range subtype.MandatoryTaxTypes {
		tax, ok := p.TaxDefinition(code)
		if !ok || slices.Contains(subtype.MandatoryTaxTypes[:i], code) {
			return invalid(setting, "unknown or duplicate mandatory tax type")
		}
		if tax.IndividualOnly && subtype.Kind != PartyKindIndividual || !p.TaxTypeAllowedForLegalForm(code, subtype.LegalForm) {
			return invalid(setting, "mandatory type incompatible with subtype")
		}
		for _, required := range tax.Prerequisites {
			if !slices.Contains(subtype.MandatoryTaxTypes, required) {
				return invalid(setting, "mandatory type missing prerequisite")
			}
		}
	}
	return nil
}
