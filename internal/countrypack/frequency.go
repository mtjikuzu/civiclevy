package countrypack

import (
	"fmt"

	"github.com/mtjikuzu/civiclevy/internal/countrypack/celguard"
)

// FrequencyGuard keeps VAT transition inputs separate from customs eligibility.
type FrequencyGuard struct {
	MinimumIntervalDays int32                    `json:"minimumIntervalDays"`
	TurnoverBands       map[string]FrequencyBand `json:"turnoverBands"`
	Inputs              []celguard.Input         `json:"inputs"`
	Approver            string                   `json:"approver"`
	Guard               celguard.Guard           `json:"guard"`
}

func (p *Pack) validateFrequencyGuards() error {
	g := p.Taxes.VAT.FrequencyGuard
	if g == nil {
		return nil
	}
	if g.MinimumIntervalDays <= 0 || len(g.TurnoverBands) != 2 {
		return invalid("taxes.vat.frequencyGuard", "positive minimum interval and both turnover bands required")
	}
	for _, name := range []string{FrequencyMonthly, "quarterly"} {
		if !p.validFrequencyBand(g.TurnoverBands[name]) {
			return invalid("taxes.vat.frequencyGuard.turnoverBands", "invalid "+name+" turnover band")
		}
	}
	types := map[string]string{}
	for _, input := range g.Inputs {
		types[input.Name] = input.Type
	}
	if len(g.Inputs) != 2 || types["current"] != "string" || types["requested"] != "string" || g.Approver != "commissioner" {
		return invalid("taxes.vat.frequencyGuard", "unsupported VAT frequency inputs or approver")
	}
	compiled, err := celguard.Compile(g.Inputs, []celguard.Guard{g.Guard})
	if err != nil {
		return fmt.Errorf("taxes.vat.frequencyGuard: %w", err)
	}
	g.Guard = compiled[0]
	return nil
}

// FrequencyDecision records the direction warning with the statutory route.
type FrequencyDecision struct {
	TaxDecision
	Warning string `json:"warning,omitempty"`
}

// VATFrequencyDecision fails closed if the pack has no exception route or
// the expression cannot be evaluated within its budget.
func (p *Pack) VATFrequencyDecision(from, to string, opts ...EvalOption) (FrequencyDecision, bool) {
	g := p.Taxes.VAT.FrequencyGuard
	if g == nil || from == to {
		return FrequencyDecision{}, false
	}
	result, err := g.Guard.Evaluate(map[string]any{"current": from, "requested": to}, newEvalConfig(opts).guardCostLimit)
	if err != nil || !result.Passed {
		return FrequencyDecision{}, false
	}
	warning := "less_frequent"
	if to == FrequencyMonthly {
		warning = "more_frequent"
	}
	decision := TaxDecision{Type: TaxTypeVAT, Outcome: g.Approver, RuleID: result.Name, PackVersion: p.Edition, Reasons: []string{from + " to " + to}}
	return FrequencyDecision{TaxDecision: decision, Warning: warning}, true
}

// FrequencyBand includes From and excludes Until. An omitted upper bound is open.
type FrequencyBand struct {
	From  string  `json:"from"`
	Until *string `json:"until,omitempty"`
}

func (p *Pack) validFrequencyBand(b FrequencyBand) bool {
	from, err := p.MoneyMinor(b.From)
	if err != nil || b.Until == nil {
		return err == nil
	}
	until, err := p.MoneyMinor(*b.Until)
	return err == nil && until > from
}

// AllowsVATTurnover checks the requested schedule against declared annual turnover.
func (p *Pack) AllowsVATTurnover(requested, turnover string) bool {
	g := p.Taxes.VAT.FrequencyGuard
	if g == nil {
		return false
	}
	b := g.TurnoverBands[requested]
	amount, err := p.MoneyMinor(turnover)
	if err != nil {
		return false
	}
	from, err := p.MoneyMinor(b.From)
	if err != nil || amount < from {
		return false
	}
	if b.Until == nil {
		return true
	}
	until, err := p.MoneyMinor(*b.Until)
	return err == nil && amount < until
}
