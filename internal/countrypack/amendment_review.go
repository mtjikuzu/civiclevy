package countrypack

import (
	"fmt"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack/celguard"
)

// FilingAmendments holds the pack's taxpayer amendment settings.
type FilingAmendments struct {
	Review FilingAmendmentReview `json:"review"`
}

// FilingAmendmentReview configures when a taxpayer amendment is sent to a
// second person for review. Thresholds are strict "above" bounds in pack money.
type FilingAmendmentReview struct {
	DecreaseAbove *string         `json:"decreaseAbove,omitempty"`
	CreditAbove   *string         `json:"creditAbove,omitempty"`
	Guard         *celguard.Guard `json:"guard,omitempty"`
}

// Amendment review trigger names. A guard reports its own name.
const (
	AmendmentReviewTriggerDecrease = "decrease_above"
	AmendmentReviewTriggerCredit   = "credit_above"

	amendmentReviewSetting = "filing.amendments.review"
	guardInputInt          = "int"
)

func amendmentReviewInputs() []celguard.Input {
	return []celguard.Input{
		{Name: "previous_tax_due", Type: guardInputInt},
		{Name: "amended_tax_due", Type: guardInputInt},
		{Name: "tax_due_change", Type: guardInputInt},
		{Name: "decrease", Type: guardInputInt},
		{Name: "credit", Type: guardInputInt},
	}
}

func (p *Pack) checkAmendments() error {
	review := p.Filing.Amendments.Review
	if review.DecreaseAbove != nil {
		if err := p.checkAmendmentThreshold(*review.DecreaseAbove,
			amendmentReviewSetting+".decreaseAbove"); err != nil {
			return err
		}
	}
	if review.CreditAbove != nil {
		if err := p.checkAmendmentThreshold(*review.CreditAbove,
			amendmentReviewSetting+".creditAbove"); err != nil {
			return err
		}
	}
	if review.Guard == nil {
		return nil
	}
	if strings.TrimSpace(review.Guard.Name) == "" ||
		strings.TrimSpace(review.Guard.Expression) == "" {
		return invalid(amendmentReviewSetting, "guard requires a name and expression")
	}
	compiled, err := celguard.Compile(amendmentReviewInputs(),
		[]celguard.Guard{*review.Guard})
	if err != nil {
		return fmt.Errorf("%s: %w", amendmentReviewSetting, err)
	}
	review.Guard = &compiled[0]
	p.Filing.Amendments.Review = review
	return nil
}

func (p *Pack) checkAmendmentThreshold(value, setting string) error {
	minor, err := parseMoneyMinor(value, p.FractionalDigits)
	if err != nil || minor < 0 {
		return invalid(setting, reasonInvalidThreshold)
	}
	return nil
}

// AmendmentReviewNeeded reports whether a taxpayer amendment from
// previousMinor to amendedMinor triggers review and names the rule that fired.
// Thresholds compare strictly above; the named guard fires when it evaluates
// true over whole minor units.
func (p *Pack) AmendmentReviewNeeded(previousMinor, amendedMinor int64,
	opts ...EvalOption,
) (bool, string, error) {
	if p == nil {
		return false, "", fmt.Errorf("pack unavailable")
	}
	review := p.Filing.Amendments.Review
	decrease, credit := int64(0), int64(0)
	if previousMinor > amendedMinor {
		decrease = previousMinor - amendedMinor
	}
	if amendedMinor < 0 {
		credit = -amendedMinor
	}
	if review.DecreaseAbove != nil {
		threshold, err := parseMoneyMinor(*review.DecreaseAbove, p.FractionalDigits)
		if err != nil {
			return false, "", fmt.Errorf("parse %s.decreaseAbove: %w",
				amendmentReviewSetting, err)
		}
		if decrease > threshold {
			return true, AmendmentReviewTriggerDecrease, nil
		}
	}
	if review.CreditAbove != nil {
		threshold, err := parseMoneyMinor(*review.CreditAbove, p.FractionalDigits)
		if err != nil {
			return false, "", fmt.Errorf("parse %s.creditAbove: %w",
				amendmentReviewSetting, err)
		}
		if credit > threshold {
			return true, AmendmentReviewTriggerCredit, nil
		}
	}
	if review.Guard == nil {
		return false, "", nil
	}
	result, err := review.Guard.Evaluate(map[string]any{
		"previous_tax_due": previousMinor,
		"amended_tax_due":  amendedMinor,
		"tax_due_change":   amendedMinor - previousMinor,
		"decrease":         decrease,
		"credit":           credit,
	}, newEvalConfig(opts).guardCostLimit)
	if err != nil {
		return false, "", fmt.Errorf("evaluate %s guard: %w",
			amendmentReviewSetting, err)
	}
	return result.Passed, result.Name, nil
}
