package countrypack

import (
	"slices"
	"strings"
	"testing"
)

const (
	touristRefundKeyMinimumSpend       = "minimumSpend"
	touristRefundKeyExitWindow         = "exitWindowDays"
	touristRefundKeyInspectionValue    = "inspectionValue"
	touristRefundKeyPayoutModes        = "payoutModes"
	touristRefundKeyCashCap            = "cashCap"
	touristRefundKeyResidencyRuleKinds = "residencyRuleKinds"
	touristRefundKeyCommission         = "maximumOperatorCommission"
	touristRefundMissingMode           = "crypto"
	touristRefundBadAmount             = "abc"
)

func touristRefundsPolicy(m map[string]any) map[string]any {
	return obj(obj(m, "payments"), "touristRefunds")
}

func TestReferencePackSetsTouristRefundPolicy(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	policy := pack.Payments.TouristRefunds
	if policy.MinimumSpend != "100.00" || policy.ExitWindowDays != 90 ||
		policy.InspectionValue != "5000.00" || policy.CashCap != "500.00" {
		t.Fatalf("payments.touristRefunds = %+v", policy)
	}
	for _, mode := range []string{
		TouristRefundPayoutCard, TouristRefundPayoutBankTransfer,
		TouristRefundPayoutCashDesk, TouristRefundPayoutOperator,
	} {
		if !slices.Contains(policy.PayoutModes, mode) {
			t.Errorf("payments.touristRefunds.payoutModes missing %q", mode)
		}
	}
	for _, kind := range []string{
		TouristRefundResidencyNonResident, TouristRefundResidencyForeignNational,
	} {
		if !slices.Contains(policy.ResidencyRuleKinds, kind) {
			t.Errorf("payments.touristRefunds.residencyRuleKinds missing %q", kind)
		}
	}
	if policy.MaximumOperatorCommission.String() != "0.10" {
		t.Fatalf("maximumOperatorCommission = %q, want 0.10", policy.MaximumOperatorCommission)
	}
}

func TestTouristRefundsCashCapRequiresCashDeskMode(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		tr := touristRefundsPolicy(m)
		set(tr, touristRefundKeyPayoutModes, []any{
			TouristRefundPayoutCard, TouristRefundPayoutBankTransfer, TouristRefundPayoutOperator,
		})
	})
	assertNamedFailure(t, err, settingTouristRefundCashCap, "")
	if !strings.Contains(err.Error(), settingTouristRefundPayoutModes) {
		t.Fatalf("error %q does not name %q", err, settingTouristRefundPayoutModes)
	}
}

func TestTouristRefundPolicyAcceptsValidVariations(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"modes without cash desk", func(m map[string]any) {
			tr := touristRefundsPolicy(m)
			set(tr, touristRefundKeyPayoutModes, []any{TouristRefundPayoutCard, TouristRefundPayoutBankTransfer})
			delete(tr, touristRefundKeyCashCap)
		}},
		{"zero commission cap", func(m map[string]any) {
			set(touristRefundsPolicy(m), touristRefundKeyCommission, "0")
		}},
		{"full commission cap", func(m map[string]any) {
			set(touristRefundsPolicy(m), touristRefundKeyCommission, "1")
		}},
		{"custom residency rule kind", func(m map[string]any) {
			set(touristRefundsPolicy(m), touristRefundKeyResidencyRuleKinds, []any{"visitor"})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := loadMutated(t, tc.mutate); err != nil {
				t.Fatalf("valid payments.touristRefunds mutation = %v", err)
			}
		})
	}
}

func TestTouristRefundPolicyRejectsInvalidConfiguration(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		setting  string
		notValue string
		mutate   func(map[string]any)
	}{
		{"missing section", settingTouristRefundMinimumSpend, "", func(m map[string]any) {
			delete(obj(m, "payments"), "touristRefunds")
		}},
		{"minimum spend empty", settingTouristRefundMinimumSpend, "", func(m map[string]any) {
			set(touristRefundsPolicy(m), touristRefundKeyMinimumSpend, "")
		}},
		{"minimum spend zero", settingTouristRefundMinimumSpend, "", func(m map[string]any) {
			set(touristRefundsPolicy(m), touristRefundKeyMinimumSpend, "0.00")
		}},
		{"minimum spend malformed", settingTouristRefundMinimumSpend, touristRefundBadAmount, func(m map[string]any) {
			set(touristRefundsPolicy(m), touristRefundKeyMinimumSpend, touristRefundBadAmount)
		}},
		{"exit window zero", settingTouristRefundExitWindowDays, "", func(m map[string]any) {
			set(touristRefundsPolicy(m), touristRefundKeyExitWindow, 0)
		}},
		{"exit window negative", settingTouristRefundExitWindowDays, "", func(m map[string]any) {
			set(touristRefundsPolicy(m), touristRefundKeyExitWindow, -7)
		}},
		{"inspection value empty", settingTouristRefundInspectionValue, "", func(m map[string]any) {
			set(touristRefundsPolicy(m), touristRefundKeyInspectionValue, "")
		}},
		{"inspection value malformed", settingTouristRefundInspectionValue, touristRefundBadAmount, func(m map[string]any) {
			set(touristRefundsPolicy(m), touristRefundKeyInspectionValue, touristRefundBadAmount)
		}},
		{"no payout modes", settingTouristRefundPayoutModes, "", func(m map[string]any) {
			set(touristRefundsPolicy(m), touristRefundKeyPayoutModes, []any{})
		}},
		{"unknown payout mode", settingTouristRefundPayoutModes, touristRefundMissingMode, func(m map[string]any) {
			set(touristRefundsPolicy(m), touristRefundKeyPayoutModes, []any{touristRefundMissingMode})
		}},
		{"duplicate payout mode", settingTouristRefundPayoutModes, "", func(m map[string]any) {
			set(touristRefundsPolicy(m), touristRefundKeyPayoutModes, []any{
				TouristRefundPayoutCard, TouristRefundPayoutCard,
			})
		}},
		{"cash desk without cash cap", settingTouristRefundCashCap, "", func(m map[string]any) {
			delete(touristRefundsPolicy(m), touristRefundKeyCashCap)
		}},
		{"cash cap zero", settingTouristRefundCashCap, "", func(m map[string]any) {
			set(touristRefundsPolicy(m), touristRefundKeyCashCap, "0.00")
		}},
		{"cash cap malformed", settingTouristRefundCashCap, touristRefundBadAmount, func(m map[string]any) {
			set(touristRefundsPolicy(m), touristRefundKeyCashCap, touristRefundBadAmount)
		}},
		{"no residency rule kinds", settingTouristRefundResidencyRuleKinds, "", func(m map[string]any) {
			set(touristRefundsPolicy(m), touristRefundKeyResidencyRuleKinds, []any{})
		}},
		{"invalid residency rule kind", settingTouristRefundResidencyRuleKinds, "", func(m map[string]any) {
			set(touristRefundsPolicy(m), touristRefundKeyResidencyRuleKinds, []any{"Not A Kind"})
		}},
		{"duplicate residency rule kind", settingTouristRefundResidencyRuleKinds, "", func(m map[string]any) {
			set(touristRefundsPolicy(m), touristRefundKeyResidencyRuleKinds, []any{
				TouristRefundResidencyNonResident, TouristRefundResidencyNonResident,
			})
		}},
		{"missing commission cap", settingTouristRefundCommission, "", func(m map[string]any) {
			delete(touristRefundsPolicy(m), touristRefundKeyCommission)
		}},
		{"commission cap above one", settingTouristRefundCommission, "", func(m map[string]any) {
			set(touristRefundsPolicy(m), touristRefundKeyCommission, "1.10")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, tc.setting, tc.notValue)
		})
	}
}
