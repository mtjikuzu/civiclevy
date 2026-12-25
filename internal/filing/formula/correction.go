package formula

import (
	"fmt"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Correction is one declared line an auto_correct equals_computed rule moves
// to its computed value. Difference is original minus corrected.
type Correction struct {
	Pointer    string
	Target     string
	Original   domain.Money
	Corrected  domain.Money
	Difference domain.Money
}

// AutoCorrections evaluates every auto_correct equals_computed rule and
// returns one correction per line whose declared value differs from the
// computed value within the rule's tolerance. A difference above the tolerance
// is a typed refusal; equal values need no correction.
func AutoCorrections(def Definition, inputs, computed map[string]any) ([]Correction, error) {
	corrections := make([]Correction, 0)
	for _, rule := range def.Validations {
		if rule.Kind != ValidationEqualsComputed || rule.Mode != ValidationModeAutoCorrect {
			continue
		}
		correction, changed, err := lineCorrection(rule, inputs, computed)
		if err != nil {
			return nil, err
		}
		if changed {
			corrections = append(corrections, correction)
		}
	}
	return corrections, nil
}

func lineCorrection(rule ValidationRule, inputs, computed map[string]any) (Correction, bool, error) {
	declaredRaw, present := inputs[rule.Target]
	if !present {
		return Correction{}, false, nil
	}
	computedRaw, present := computed[rule.Target]
	if !present {
		return Correction{}, false,
			fmt.Errorf("%w: missing computed value for %s", ErrInvalidValue, rule.Target)
	}
	declared, ok := declaredRaw.(domain.Money)
	if !ok {
		return Correction{}, false,
			fmt.Errorf("%w: %s is not money", ErrInvalidValue, rule.Target)
	}
	corrected, ok := computedRaw.(domain.Money)
	if !ok {
		return Correction{}, false,
			fmt.Errorf("%w: computed %s is not money", ErrInvalidValue, rule.Target)
	}
	difference, err := absoluteMoneyDifference(declared, corrected)
	if err != nil {
		return Correction{}, false, fmt.Errorf("%w: %w", ErrInvalidValue, err)
	}
	if difference.MinorUnits() == 0 {
		return Correction{}, false, nil
	}
	if difference.MinorUnits() > rule.Tolerance {
		return Correction{}, false, fmt.Errorf(
			"%w: %s differs from the computed value by %d minor units above tolerance %d",
			ErrInvalidValue, rule.Target, difference.MinorUnits(), rule.Tolerance)
	}
	signed, err := declared.Sub(corrected)
	if err != nil {
		return Correction{}, false, err
	}
	return Correction{
		Pointer: rule.Pointer, Target: rule.Target,
		Original: declared, Corrected: corrected, Difference: signed,
	}, true, nil
}
