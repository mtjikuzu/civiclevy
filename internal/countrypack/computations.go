package countrypack

import (
	"strconv"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const reasonComputationWrongType = "computation kind applied to wrong type"

// Formula kinds a return definition may compute in Go.
const (
	FormulaKindSum          = "sum"
	FormulaKindSubtract     = "subtract"
	FormulaKindMultiplyRate = "multiply_rate"
	FormulaKindClamp        = "clamp"
	FormulaKindBracket      = "bracket"
)

// Computation declares one computed form field. Target names a declared field;
// Inputs name other declared fields or computed targets. Min and Max are clamp
// bounds written as strings matching the target field's type.
type Computation struct {
	Target       string   `json:"target"`
	Kind         string   `json:"kind"`
	Inputs       []string `json:"inputs,omitempty"`
	RateTable    string   `json:"rateTable,omitempty"`
	BracketTable string   `json:"bracketTable,omitempty"`
	Min          string   `json:"min,omitempty"`
	Max          string   `json:"max,omitempty"`
}

func (p *Pack) checkDefinitionComputations(def ReturnDefinition, setting string) error {
	fields := make(map[string]ReturnField, len(def.Fields))
	for _, field := range def.Fields {
		fields[field.ID] = field
	}
	targets := make(map[string]bool, len(def.Computations))
	for _, comp := range def.Computations {
		if err := p.checkComputation(comp, def, fields, targets, setting); err != nil {
			return err
		}
		targets[comp.Target] = true
	}
	return checkComputationCycles(def.Computations, targets, setting)
}

func (p *Pack) checkComputation(comp Computation, def ReturnDefinition, fields map[string]ReturnField, targets map[string]bool, setting string) error {
	target, ok := fields[comp.Target]
	if !ok || comp.Target == "" {
		return invalid(setting, "computation names unknown field")
	}
	if targets[comp.Target] {
		return invalid(setting, "duplicate computation target")
	}
	if err := checkComputationInputs(comp, fields, setting); err != nil {
		return err
	}
	switch comp.Kind {
	case FormulaKindSum, FormulaKindSubtract:
		return checkAggregateComputation(comp, target, fields, setting)
	case FormulaKindMultiplyRate:
		return checkRateComputation(comp, target, def, fields, setting)
	case FormulaKindClamp:
		return p.checkClampComputation(comp, target, fields, setting)
	case FormulaKindBracket:
		return checkBracketComputation(comp, target, def, fields, setting)
	default:
		return invalid(setting, "unknown computation kind")
	}
}

func checkComputationInputs(comp Computation, fields map[string]ReturnField, setting string) error {
	seen := make(map[string]bool, len(comp.Inputs))
	for _, input := range comp.Inputs {
		if _, ok := fields[input]; !ok {
			return invalid(setting, "computation names unknown field")
		}
		if seen[input] {
			return invalid(setting, "duplicate computation input")
		}
		seen[input] = true
	}
	return nil
}

func checkAggregateComputation(comp Computation, target ReturnField, fields map[string]ReturnField, setting string) error {
	if comp.RateTable != "" || comp.BracketTable != "" || comp.Min != "" || comp.Max != "" {
		return invalid(setting, "aggregate computation takes only inputs")
	}
	if target.Type != FieldTypeMoney && target.Type != FieldTypeWholeNumber {
		return invalid(setting, reasonComputationWrongType)
	}
	if len(comp.Inputs) == 0 {
		return invalid(setting, "missing computation inputs")
	}
	for _, input := range comp.Inputs {
		if fields[input].Type != target.Type {
			return invalid(setting, reasonComputationWrongType)
		}
	}
	return nil
}

func checkRateComputation(comp Computation, target ReturnField, def ReturnDefinition, fields map[string]ReturnField, setting string) error {
	if comp.Min != "" || comp.Max != "" || comp.BracketTable != "" {
		return invalid(setting, "multiply_rate takes no clamp bounds or bracket table")
	}
	if target.Type != FieldTypeMoney {
		return invalid(setting, reasonComputationWrongType)
	}
	if _, ok := def.RateTables[comp.RateTable]; !ok || comp.RateTable == "" {
		return invalid(setting, "unknown rate table")
	}
	if len(comp.Inputs) != 1 {
		return invalid(setting, "multiply_rate needs one input")
	}
	if fields[comp.Inputs[0]].Type != FieldTypeMoney {
		return invalid(setting, reasonComputationWrongType)
	}
	return nil
}

func (p *Pack) checkClampComputation(comp Computation, target ReturnField, fields map[string]ReturnField, setting string) error {
	if comp.RateTable != "" || comp.BracketTable != "" {
		return invalid(setting, "clamp takes no rate table or bracket table")
	}
	if target.Type != FieldTypeMoney && target.Type != FieldTypeWholeNumber {
		return invalid(setting, reasonComputationWrongType)
	}
	if len(comp.Inputs) != 1 {
		return invalid(setting, "clamp needs one input")
	}
	if fields[comp.Inputs[0]].Type != target.Type {
		return invalid(setting, reasonComputationWrongType)
	}
	minimum, hasMin, err := p.parseClampBound(comp.Min, target.Type, setting)
	if err != nil {
		return err
	}
	maximum, hasMax, err := p.parseClampBound(comp.Max, target.Type, setting)
	if err != nil {
		return err
	}
	if !hasMin && !hasMax {
		return invalid(setting, "clamp needs a bound")
	}
	if hasMin && hasMax && minimum > maximum {
		return invalid(setting, "clamp minimum exceeds maximum")
	}
	return nil
}

func checkBracketComputation(comp Computation, target ReturnField, def ReturnDefinition, fields map[string]ReturnField, setting string) error {
	if comp.RateTable != "" || comp.Min != "" || comp.Max != "" {
		return invalid(setting, "bracket takes only a bracket table and input")
	}
	if target.Type != FieldTypeMoney {
		return invalid(setting, reasonComputationWrongType)
	}
	if _, ok := def.BracketTables[comp.BracketTable]; !ok || comp.BracketTable == "" {
		return invalid(setting, "unknown bracket table")
	}
	if len(comp.Inputs) != 1 {
		return invalid(setting, "bracket needs one input")
	}
	if fields[comp.Inputs[0]].Type != FieldTypeMoney {
		return invalid(setting, reasonComputationWrongType)
	}
	return nil
}

func (p *Pack) parseClampBound(raw, fieldType, setting string) (int64, bool, error) {
	if raw == "" {
		return 0, false, nil
	}
	if fieldType == FieldTypeMoney {
		_, minor, err := domain.ParseMoneyInput(raw, p.FractionalDigits)
		if err != nil {
			return 0, false, invalid(setting, "invalid clamp bound")
		}
		return minor, true, nil
	}
	bound, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, false, invalid(setting, "invalid clamp bound")
	}
	return bound, true, nil
}

func checkComputationCycles(comps []Computation, targets map[string]bool, setting string) error {
	byTarget := make(map[string]Computation, len(comps))
	for _, comp := range comps {
		byTarget[comp.Target] = comp
	}
	walker := cycleWalker{targets: targets, byTarget: byTarget, state: map[string]int{}}
	for _, comp := range comps {
		if err := walker.visit(comp.Target, setting); err != nil {
			return err
		}
	}
	return nil
}

type cycleWalker struct {
	targets  map[string]bool
	byTarget map[string]Computation
	state    map[string]int
}

func (w *cycleWalker) visit(target, setting string) error {
	switch w.state[target] {
	case 1:
		return invalid(setting, "computation cycle")
	case 2:
		return nil
	}
	w.state[target] = 1
	for _, input := range w.byTarget[target].Inputs {
		if !w.targets[input] {
			continue
		}
		if err := w.visit(input, setting); err != nil {
			return err
		}
	}
	w.state[target] = 2
	return nil
}
