package countrypack

// FrequencyNonRegular explicitly reports that Filing has no recurring periods.
const FrequencyNonRegular = "non_regular"

// CadenceMonths returns the length of a recurring cadence. Occasional filing
// is a known policy with no recurring months.
func CadenceMonths(frequency string) (int, bool) {
	switch frequency {
	case FrequencyMonthly:
		return 1, true
	case "every_two_months":
		return 2, true
	case "quarterly":
		return 3, true
	case "semi_annual":
		return 6, true
	case "annual":
		return 12, true
	case "occasional", FrequencyNonRegular:
		return 0, true
	default:
		return 0, false
	}
}

func (p *Pack) cadence(tax TaxType) string {
	if tax.Code == TaxTypeVAT {
		return p.Taxes.VAT.Frequency
	}
	if tax.FrequencyGuard != nil {
		return tax.FrequencyGuard.Standard
	}
	return tax.Frequency
}

// ActivationCadence distinguishes an incomplete scheduled policy from a
// registration that deliberately carries no recurring filing obligation.
func (p *Pack) ActivationCadence(code string) (string, bool) {
	tax, ok := p.TaxDefinition(code)
	if !ok {
		return "", false
	}
	frequency := p.cadence(tax)
	if frequency == "" {
		return "", !tax.Scheduled
	}
	months, valid := CadenceMonths(frequency)
	if months == 0 {
		return "", valid && !tax.Scheduled
	}
	return frequency, true
}

func (p *Pack) validateCadences() error {
	for _, tax := range p.Taxes.Types {
		path := "taxes.types." + tax.Code + ".frequency"
		if tax.Frequency != "" && (tax.Code == TaxTypeVAT || tax.FrequencyGuard != nil) {
			return invalid(path, "duplicate cadence policy")
		}
		// An omitted cadence must remain repairable by due work after pack reload.
		if p.cadence(tax) == "" {
			continue
		}
		if _, valid := p.ActivationCadence(tax.Code); !valid {
			return invalid(path, "unsupported or contradictory filing cadence")
		}
	}
	return nil
}
