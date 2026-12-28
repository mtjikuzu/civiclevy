package countrypack

// SetOffPolicy ranks taxpayer accounts by tax type and identifies hold kinds
// that prevent an otherwise collectable debt from being set off.
type SetOffPolicy struct {
	ClearingAccount       string   `json:"clearingAccount"`
	MandatoryBeforeRefund bool     `json:"mandatoryBeforeRefund"`
	AccountOrder          []string `json:"accountOrder"`
	ExcludedHolds         []string `json:"excludedHolds"`
	SkipStatuteBarred     bool     `json:"skipStatuteBarred"`
	Order                 string   `json:"order"`
	PlanInstalments       string   `json:"planInstalments"`
}

const (
	setOffOrderSetting             = "accounting.setOff.order"
	setOffOrderAccount             = "account_order"
	setOffOrderOldestDueFirst      = "oldest_due_first"
	setOffPlanInstalmentsSetting   = "accounting.setOff.planInstalments"
	setOffPlanInstalmentsExcluded  = "excluded"
	setOffPlanInstalmentsTailFirst = "tail_first"
)

// EffectiveOrder returns the configured set-off order. A pack that predates
// the setting keeps the historical account order.
func (s SetOffPolicy) EffectiveOrder() string {
	if s.Order == "" {
		return setOffOrderAccount
	}
	return s.Order
}

// EffectivePlanInstalments returns how a refund's set-off treats plan
// instalments. A pack that predates the setting leaves them excluded.
func (s SetOffPolicy) EffectivePlanInstalments() string {
	if s.PlanInstalments == "" {
		return setOffPlanInstalmentsExcluded
	}
	return s.PlanInstalments
}

func (s SetOffPolicy) checkPlanInstalments() error {
	if s.PlanInstalments != "" && s.PlanInstalments != setOffPlanInstalmentsExcluded &&
		s.PlanInstalments != setOffPlanInstalmentsTailFirst {
		return invalid(setOffPlanInstalmentsSetting, "unknown plan instalment set-off rule")
	}
	return nil
}

func (p *Pack) checkSetOff() error {
	const order = "accounting.setOff.accountOrder"
	const holds = "accounting.setOff.excludedHolds"
	s := p.Accounting.SetOff
	if !s.MandatoryBeforeRefund {
		return invalid("accounting.setOff.mandatoryBeforeRefund", "set-off is required before refund")
	}
	if s.Order != "" && s.Order != setOffOrderAccount && s.Order != setOffOrderOldestDueFirst {
		return invalid(setOffOrderSetting, "unknown set-off order")
	}
	if err := s.checkPlanInstalments(); err != nil {
		return err
	}
	if len(s.AccountOrder) != len(p.Taxes.Types) {
		return invalid(order, "rank every tax type exactly once")
	}
	code := func(v string) string { return v }
	if err := unique(order, s.AccountOrder, code); err != nil {
		return err
	}
	for _, tax := range s.AccountOrder {
		if !p.HasTaxType(tax) {
			return invalid(order, "unknown tax type")
		}
	}
	if s.ExcludedHolds == nil {
		return invalid(holds, "missing hold exclusions")
	}
	if err := unique(holds, s.ExcludedHolds, code); err != nil {
		return err
	}
	for _, kind := range s.ExcludedHolds {
		switch kind {
		case "dispute", "relief", "extension", "plan", "refund_verify":
		default:
			return invalid(holds, "unknown hold kind")
		}
	}
	return nil
}
