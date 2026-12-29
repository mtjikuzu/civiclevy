package paymentcontract

import (
	"strings"
	"time"
)

// ValidTarget reports whether optional payment target fields are consistent.
// A period requires a registration and tax type and ends after it starts.
// An advance purpose also requires that registration, tax type and period.
// A non-tax purpose requires a revenue code.
func ValidTarget(registration, taxType, liability, periodStart, periodEnd, plan, purpose string, revenueCode ...string) bool {
	code, ok := optionalRevenueCode(revenueCode)
	if !ok || !validTargetFields(registration, taxType, liability, periodStart, periodEnd, plan, purpose, code) {
		return false
	}
	if purpose == PurposeNonTax {
		return code != ""
	}
	if code != "" {
		return false
	}
	return validTaxTarget(registration, periodStart, periodEnd, purpose)
}

func optionalRevenueCode(values []string) (string, bool) {
	switch len(values) {
	case 0:
		return "", true
	case 1:
		return values[0], true
	default:
		return "", false
	}
}

func validTargetFields(fields ...string) bool {
	empty := true
	for _, field := range fields {
		if field == "" {
			continue
		}
		empty = false
		if strings.TrimSpace(field) == "" {
			return false
		}
	}
	if empty {
		return false
	}
	return (fields[0] == "") == (fields[1] == "") &&
		(fields[3] == "") == (fields[4] == "")
}

func validTaxTarget(registration, periodStart, periodEnd, purpose string) bool {
	if periodStart == "" {
		return purpose != PurposeAdvance
	}
	start, errStart := time.Parse(time.DateOnly, periodStart)
	end, errEnd := time.Parse(time.DateOnly, periodEnd)
	return errStart == nil && errEnd == nil && end.After(start) && registration != ""
}
