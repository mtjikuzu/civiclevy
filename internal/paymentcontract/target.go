package paymentcontract

import (
	"strings"
	"time"
)

// ValidTarget reports whether optional payment target fields are consistent.
// A period requires a registration and tax type and ends after it starts.
// An advance purpose also requires that registration, tax type and period.
func ValidTarget(registration, taxType, liability, periodStart, periodEnd, plan, purpose string) bool {
	fields := [7]string{registration, taxType, liability, periodStart, periodEnd, plan, purpose}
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
	if empty || (registration == "") != (taxType == "") {
		return false
	}
	if (periodStart == "") != (periodEnd == "") {
		return false
	}
	if periodStart == "" {
		return purpose != PurposeAdvance
	}
	start, errStart := time.Parse(time.DateOnly, periodStart)
	end, errEnd := time.Parse(time.DateOnly, periodEnd)
	return errStart == nil && errEnd == nil && end.After(start) && registration != ""
}
