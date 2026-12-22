package countrypack

import (
	"fmt"
	"slices"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/countrypack/celguard"
)

// FrequencyGuard defines a statutory exception route for one tax type.
type FrequencyGuard struct {
	Chain               []approval.Level         `json:"chain"`
	MinimumIntervalDays int32                    `json:"minimumIntervalDays"`
	TurnoverBands       map[string]FrequencyBand `json:"turnoverBands"`
	// Standard supplies the current cadence for registrations without an activation schedule.
	Standard string           `json:"standard,omitempty"`
	Inputs   []celguard.Input `json:"inputs"`
	Approver string           `json:"approver"`
	Guard    celguard.Guard   `json:"guard"`
}

func (p *Pack) validateFrequencyGuards() error {
	if g := p.Taxes.VAT.FrequencyGuard; g != nil {
		if err := p.compileFrequencyGuard(g, "taxes.vat.frequencyGuard", FrequencyMonthly, "quarterly", "non_regular"); err != nil {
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
		if err := p.compileFrequencyGuard(g, path, "non_regular"); err != nil {
			return err
		}
	}
	return nil
}

func (p *Pack) compileFrequencyGuard(g *FrequencyGuard, path string, targets ...string) error {
	if g.MinimumIntervalDays <= 0 || len(g.TurnoverBands) != len(targets) {
		return invalid(path, "positive minimum interval and turnover bands required")
	}
	for _, name := range targets {
		if !p.validFrequencyBand(g.TurnoverBands[name]) {
			return invalid(path+".turnoverBands", "invalid "+name+" turnover band")
		}
	}
	types := map[string]string{}
	for _, input := range g.Inputs {
		types[input.Name] = input.Type
	}
	if len(g.Inputs) != 2 || types["current"] != "string" || types["requested"] != "string" || g.Approver != "commissioner" {
		return invalid(path, "unsupported frequency inputs or approver")
	}
	// Registry stores exactly one recommendation and one final decision.
	expected := []approval.Level{{Role: supervisorRole, Minimum: 1}, {Role: g.Approver, Minimum: 1}}
	if !slices.Equal(g.Chain, expected) {
		return invalid(path+".chain", "expected one supervisor and one statutory approver")
	}
	schedule := approval.Schedule{Chain: g.Chain}
	if err := schedule.Validate(p.approvalRoles()); err != nil {
		return invalid(path+".chain", err.Error())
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

// FrequencyIntervalDays returns the wait between approvals for a tax type.
// A type without a route is refused by FrequencyDecision.
func (p *Pack) FrequencyIntervalDays(code string) int32 {
	if g := p.frequencyGuard(code); g != nil {
		return g.MinimumIntervalDays
	}
	return 0
}

// FrequencyDecision records the direction warning with the statutory route.
type FrequencyDecision struct {
	TaxDecision
	Chain   []approval.Level `json:"chain"`
	Warning string           `json:"warning,omitempty"`
}

// VATFrequencyDecision evaluates the VAT exception route.
func (p *Pack) VATFrequencyDecision(from, to string, opts ...EvalOption) (FrequencyDecision, bool) {
	return p.FrequencyDecision(TaxTypeVAT, from, to, opts...)
}

// FrequencyDecision fails closed on missing routes and evaluation errors.
func (p *Pack) FrequencyDecision(code, from, to string, opts ...EvalOption) (FrequencyDecision, bool) {
	g := p.frequencyGuard(code)
	if g == nil || to == "" || from == to {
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
	decision := TaxDecision{Type: code, Outcome: g.Approver, RuleID: result.Name, PackVersion: p.Edition, Reasons: []string{from + " to " + to}}
	return FrequencyDecision{TaxDecision: decision, Chain: slices.Clone(g.Chain), Warning: warning}, true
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

// AllowsFrequencyTurnover checks the requested schedule against declared annual turnover.
func (p *Pack) AllowsFrequencyTurnover(code, requested, turnover string) bool {
	g := p.frequencyGuard(code)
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
