package paymentcontract

import (
	"strings"
	"time"
)

// PaymentTarget is the shared cleared-payment target shape. An advance purpose
// also names the account's registration and tax type and the period it is
// earmarked for.
type PaymentTarget struct {
	RegistrationReference string `json:"registration_reference,omitempty"`
	TaxType               string `json:"tax_type,omitempty"`
	LiabilityReference    string `json:"liability_reference,omitempty"`
	PlanReference         string `json:"plan_reference,omitempty"`
	Purpose               string `json:"purpose,omitempty"`
	PeriodStart           string `json:"period_start,omitempty"`
	PeriodEnd             string `json:"period_end,omitempty"`
}

// Valid checks the target's shape without reading the pack or the ledger.
func (t *PaymentTarget) Valid() bool {
	if t == nil {
		return true
	}
	if *t == (PaymentTarget{}) || (t.RegistrationReference == "") != (t.TaxType == "") {
		return false
	}
	for _, field := range []string{t.RegistrationReference, t.TaxType, t.LiabilityReference, t.PlanReference,
		t.Purpose, t.PeriodStart, t.PeriodEnd} {
		if field != "" && strings.TrimSpace(field) == "" {
			return false
		}
	}
	if (t.PeriodStart == "") != (t.PeriodEnd == "") {
		return false
	}
	if t.PeriodStart != "" {
		start, errStart := time.Parse(time.DateOnly, t.PeriodStart)
		end, errEnd := time.Parse(time.DateOnly, t.PeriodEnd)
		if errStart != nil || errEnd != nil || !end.After(start) {
			return false
		}
	}
	return t.Purpose != PurposeAdvance || t.RegistrationReference != "" && t.PeriodStart != ""
}
