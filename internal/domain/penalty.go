package domain

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Penalty formulas shared by the pack loader and Accounting.
const (
	Fixed                 = "fixed"
	PercentOfTax          = "percent_of_tax"
	PercentPerMonthUnpaid = "percent_per_month_unpaid"
	PerDayLate            = "per_day_late"
)

// PenaltyRule applies across a penalty kind's dated rates. Ratios are
// decimal shares (0.10 means ten percent). WaiveFirst counts late filings
// including the current filing, within the supplied lookback.
type PenaltyRule struct {
	Formula    string `json:"formula"`
	CapAmount  string `json:"capAmount,omitempty"`
	CapRatio   string `json:"capRatio,omitempty"`
	WaiveFirst int    `json:"waiveFirst,omitempty"`
}

// Validate checks the formula and its single cap at the pack currency scale.
func (r PenaltyRule) Validate(scale int) error {
	kinds := []string{Fixed, PercentOfTax, PercentPerMonthUnpaid, PerDayLate}
	if !slices.Contains(kinds, r.Formula) {
		return fmt.Errorf("expected formula from %s", strings.Join(kinds, ", "))
	}
	if r.WaiveFirst < 0 {
		return errors.New("waiveFirst must be nonnegative")
	}
	if (r.CapAmount == "") == (r.CapRatio == "") {
		return errors.New("expected exactly one of capAmount and capRatio")
	}
	if r.CapAmount != "" {
		_, _, err := ParseMoneyInput(r.CapAmount, scale)
		return err
	}
	_, err := ParseDecimal(r.CapRatio, maxDecimalFractionDigits)
	return err
}
