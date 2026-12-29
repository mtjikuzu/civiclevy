package paymentcontract

import (
	"strings"
	"time"
)

// ValidTarget reports whether optional payment target fields are consistent.
// A period requires a registration and tax type and ends after it starts.
// An advance purpose also requires that registration, tax type and period.
func ValidTarget(registration, taxType, liability, periodStart, periodEnd, plan, purpose string) bool {
	return targetFields{
		RegistrationReference: registration, TaxType: taxType, LiabilityReference: liability,
		PeriodStart: periodStart, PeriodEnd: periodEnd, PlanReference: plan, Purpose: purpose,
	}.valid()
}

type targetFields struct {
	RegistrationReference, TaxType, LiabilityReference string
	PeriodStart, PeriodEnd, PlanReference, Purpose     string
	RevenueCode                                        string
}

func (f targetFields) valid() bool {
	if !validTargetFields(f) {
		return false
	}
	if f.Purpose == PurposeNonTax {
		return f.RevenueCode != ""
	}
	if f.RevenueCode != "" {
		return false
	}
	return validTaxTarget(f.RegistrationReference, f.PeriodStart, f.PeriodEnd, f.Purpose)
}

func validTargetFields(f targetFields) bool {
	fields := []string{f.RegistrationReference, f.TaxType, f.LiabilityReference,
		f.PeriodStart, f.PeriodEnd, f.PlanReference, f.Purpose, f.RevenueCode}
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
	return (f.RegistrationReference == "") == (f.TaxType == "") &&
		(f.PeriodStart == "") == (f.PeriodEnd == "")
}

func validTaxTarget(registration, periodStart, periodEnd, purpose string) bool {
	if periodStart == "" {
		return purpose != PurposeAdvance
	}
	start, errStart := time.Parse(time.DateOnly, periodStart)
	end, errEnd := time.Parse(time.DateOnly, periodEnd)
	return errStart == nil && errEnd == nil && end.After(start) && registration != ""
}
