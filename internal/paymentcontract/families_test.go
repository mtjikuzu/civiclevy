package paymentcontract

import "testing"

func TestSenderFamiliesMapEveryMessage(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		ActionPaymentCleared:           FamilyClearing,
		"payment_problem_reported":     FamilyClearing,
		"refund_reservation_requested": FamilyRefund,
		"refund_reservation_reduced":   FamilyRefund,
		"refund_hold_released":         FamilyRefund,
		"refund_cancelled":             FamilyRefund,
		"refund_approved":              FamilyRefund,
		"refund_disbursed":             FamilyRefund,
		"refund_agency_offset":         FamilyRefund,
		"refund_failed":                FamilyRefund,
		"refund_recalled":              FamilyRefund,
		RefundInterestAction:           FamilyRefund,
		VerificationDepositAction:      FamilyRefund,
		DepositReversalAction:          FamilyRefund,
		TouristReversalAction:          FamilyTouristRefund,
		"plan_activated":               FamilyPlan,
		"plan_terminated":              FamilyPlan,
		"tourist_refund_paid":          FamilyTouristRefund,
	}
	for action, family := range want {
		got, ok := FamilyForAction(action)
		if !ok || got != family {
			t.Errorf("FamilyForAction(%q) = %q, %t; want %q", action, got, ok, family)
		}
		got, ok = FamilyForMessage(TypePrefix + action)
		if !ok || got != family {
			t.Errorf("FamilyForMessage(%q) = %q, %t; want %q", TypePrefix+action, got, ok, family)
		}
	}
	for action := range Instructions() {
		if _, ok := want[action]; !ok {
			t.Errorf("instruction %q has no expected family in the table", action)
		}
	}
	if _, ok := FamilyForAction("unknown"); ok {
		t.Fatal("unknown action mapped to a family")
	}
	if _, ok := FamilyForMessage("other." + ActionPaymentCleared); ok {
		t.Fatal("message without the Payments prefix mapped to a family")
	}
	families := SenderFamilies()
	if len(families) != 4 || families[0] != FamilyClearing || families[1] != FamilyRefund ||
		families[2] != FamilyPlan || families[3] != FamilyTouristRefund {
		t.Fatalf("families = %v", families)
	}
	families[0] = "mutated"
	if SenderFamilies()[0] != FamilyClearing {
		t.Fatal("SenderFamilies exposed its backing slice")
	}
}
