package paymentcontract

import "testing"

func TestPaymentTargetValidity(t *testing.T) {
	t.Parallel()
	var nilTarget *PaymentTarget
	if !nilTarget.Valid() {
		t.Fatal("nil target is valid")
	}
	for _, target := range []PaymentTarget{
		{PlanReference: "PLAN-1"},
		{Purpose: "tax"},
		{LiabilityReference: "LIA-1"},
		{RegistrationReference: "REG-1", TaxType: "vat"},
		{RegistrationReference: "REG-1", TaxType: "vat", Purpose: "instalment", PeriodStart: "2026-01-01", PeriodEnd: "2027-01-01"},
		{RegistrationReference: "REG-1", TaxType: "vat", Purpose: PurposeAdvance, PeriodStart: "2026-01-01", PeriodEnd: "2027-01-01"},
	} {
		if !target.Valid() {
			t.Errorf("valid target %+v", target)
		}
	}
	for _, target := range []PaymentTarget{
		{}, {RegistrationReference: "REG-1"}, {TaxType: "vat"}, {Purpose: " "},
		{RegistrationReference: "REG-1", TaxType: "vat", Purpose: "advance"},
		{RegistrationReference: "REG-1", TaxType: "vat", Purpose: "advance", PeriodStart: "2026-01-01"},
		{RegistrationReference: "REG-1", TaxType: "vat", Purpose: "advance", PeriodStart: "2026-01-01", PeriodEnd: "2026-01-01"},
		{RegistrationReference: "REG-1", TaxType: "vat", Purpose: "advance", PeriodStart: "2026-02-31", PeriodEnd: "2027-01-01"},
		{RegistrationReference: "REG-1", TaxType: "vat", PeriodStart: "2026-01-01", PeriodEnd: "2027-01-01", PlanReference: " "},
		{Purpose: "advance", PeriodStart: "2026-01-01", PeriodEnd: "2027-01-01"},
	} {
		if target.Valid() {
			t.Errorf("invalid target %+v", target)
		}
	}
}
