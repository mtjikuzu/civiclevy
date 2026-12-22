package countrypack

import (
	"fmt"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack/celguard"
)

// FrequencyGuard defines a statutory exception route for one tax type.
type FrequencyGuard struct {
	// Standard supplies the current cadence for registrations without an activation schedule.
	Standard string           `json:"standard,omitempty"`
	Inputs   []celguard.Input `json:"inputs"`
	Approver string           `json:"approver"`
	Guard    celguard.Guard   `json:"guard"`
}

func (p *Pack) validateFrequencyGuards() error {
	if g := p.Taxes.VAT.FrequencyGuard; g != nil {
		if err := g.compile("taxes.vat.frequencyGuard"); err != nil {
			return err
		}
	}
	for _, tax := range p.Taxes.Types {
		g := tax.FrequencyGuard
		if g == nil {
			continue
		}
		path := "taxes.types." + tax.Code + ".frequencyGuard"
		if tax.Code == TaxTypeVAT || strings.TrimSpace(g.Standard) == "" {
			return invalid(path, "expected a non-VAT type with a standard frequency")
		}
		if err := g.compile(path); err != nil {
			return err
		}
	}
	return nil
}

func (g *FrequencyGuard) compile(path string) error {
	types := map[string]string{}
	for _, input := range g.Inputs {
		types[input.Name] = input.Type
	}
	if len(g.Inputs) != 2 || types["current"] != "string" || types["requested"] != "string" || g.Approver != "commissioner" {
		return invalid(path, "unsupported frequency inputs or approver")
	}
	compiled, err := celguard.Compile(g.Inputs, []celguard.Guard{g.Guard})
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	g.Guard = compiled[0]
	return nil
}

func (p *Pack) frequencyGuard(code string) *FrequencyGuard {
	if code == TaxTypeVAT {
		return p.Taxes.VAT.FrequencyGuard
	}
	for _, tax := range p.Taxes.Types {
		if tax.Code == code {
			return tax.FrequencyGuard
		}
	}
	return nil
}

// StandardFrequency returns the baseline for an unscheduled account.
func (p *Pack) StandardFrequency(code string) string {
	if g := p.frequencyGuard(code); g != nil {
		return g.Standard
	}
	return ""
}

// VATFrequencyDecision evaluates the VAT exception route.
func (p *Pack) VATFrequencyDecision(from, to string, opts ...EvalOption) (TaxDecision, bool) {
	return p.FrequencyDecision(TaxTypeVAT, from, to, opts...)
}

// FrequencyDecision fails closed on missing routes and evaluation errors.
func (p *Pack) FrequencyDecision(code, from, to string, opts ...EvalOption) (TaxDecision, bool) {
	g := p.frequencyGuard(code)
	if g == nil || to == "" || from == to {
		return TaxDecision{}, false
	}
	result, err := g.Guard.Evaluate(map[string]any{"current": from, "requested": to}, newEvalConfig(opts).guardCostLimit)
	if err != nil || !result.Passed {
		return TaxDecision{}, false
	}
	return TaxDecision{Type: code, Outcome: g.Approver, RuleID: result.Name, PackVersion: p.Edition, Reasons: []string{from + " to " + to}}, true
}
