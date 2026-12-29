package paymentcontract

import "testing"

func TestValidTargetFields(t *testing.T) {
	t.Parallel()
	const (
		reg, tax = "REG-1", "vat"
		jan, feb = "2026-01-01", "2026-02-01"
	)
	for _, tc := range []struct {
		name                                    string
		registration, taxType, liability, start string
		end, plan, purpose, code                string
		want                                    bool
	}{
		{"empty", "", "", "", "", "", "", "", "", false},
		{"registration", reg, tax, "", "", "", "", "", "", true},
		{"liability", "", "", "LIAB-1", "", "", "", "", "", true},
		{"plan", "", "", "", "", "", "PLAN-1", "", "", true},
		{"purpose", "", "", "", "", "", "", "instalment", "", true},
		{"period", reg, tax, "", jan, feb, "", "", "", true},
		{"advance period", reg, tax, "", jan, feb, "", "advance", "", true},
		{"non-tax receipt", "", "", "", "", "", "", "non_tax", "fees", true},
		{"non-tax without code", "", "", "", "", "", "", "non_tax", "", false},
		{"non-tax with account", reg, tax, "", "", "", "", "non_tax", "fees", true},
		{"non-tax with plan", "", "", "", "", "", "PLAN-1", "non_tax", "fees", true},
		{"code without non-tax", "", "", "", "", "", "", "instalment", "fees", false},
		{"code only", "", "", "", "", "", "", "", "fees", false},
		{"advance without period", reg, tax, "", "", "", "", "advance", "", false},
		{"advance without account", "", "", "", jan, feb, "", "advance", "", false},
		{"whitespace", " ", "", "LIAB-1", "", "", "", "", "", false},
		{"whitespace code", "", "", "", "", "", "", "non_tax", " ", false},
		{"tax type alone", "", tax, "LIAB-1", "", "", "", "", "", false},
		{"half period", reg, tax, "", jan, "", "", "", "", false},
		{"reversed period", reg, tax, "", feb, jan, "", "", "", false},
		{"bad date", reg, tax, "", "2026-02-31", feb, "", "", "", false},
		{"period without account", "", "", "", jan, feb, "", "", "", false},
	} {
		got := targetFields{
			RegistrationReference: tc.registration, TaxType: tc.taxType, LiabilityReference: tc.liability,
			PeriodStart: tc.start, PeriodEnd: tc.end, PlanReference: tc.plan, Purpose: tc.purpose,
			RevenueCode: tc.code,
		}.valid()
		if got != tc.want {
			t.Errorf("%s: got %t, want %t", tc.name, got, tc.want)
		}
		if tc.code == "" {
			got := ValidTarget(tc.registration, tc.taxType, tc.liability, tc.start, tc.end, tc.plan, tc.purpose)
			if got != tc.want {
				t.Errorf("%s with ValidTarget: got %t, want %t", tc.name, got, tc.want)
			}
		}
	}
}
