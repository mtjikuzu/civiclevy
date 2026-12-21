package countrypack

import (
	"fmt"

	"github.com/mtjikuzu/civiclevy/internal/countrypack/celguard"
)

// FrequencyGuard keeps VAT transition inputs separate from customs eligibility.
type FrequencyGuard struct {
	Inputs   []celguard.Input `json:"inputs"`
	Approver string           `json:"approver"`
	Guard    celguard.Guard   `json:"guard"`
}

func (p *Pack) validateFrequencyGuards() error {
	g := p.Taxes.VAT.FrequencyGuard
	if g == nil {
		return nil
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

// VATFrequencyDecision fails closed if the pack has no exception route or
// the expression cannot be evaluated within its budget.
func (p *Pack) VATFrequencyDecision(from, to string, opts ...EvalOption) (TaxDecision, bool) {
	g := p.Taxes.VAT.FrequencyGuard
	if g == nil || from == to {
		return TaxDecision{}, false
	}
	result, err := g.Guard.Evaluate(map[string]any{"current": from, "requested": to}, newEvalConfig(opts).guardCostLimit)
	if err != nil || !result.Passed {
		return TaxDecision{}, false
	}
	return TaxDecision{Type: TaxTypeVAT, Outcome: g.Approver, RuleID: result.Name, PackVersion: p.Edition, Reasons: []string{from + " to " + to}}, true
}
