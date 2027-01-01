package paymentcontract

import "strings"

// SimulatedSenderPrefix reserves the "payments-" event ID namespace for
// simulated intake. Real instructions share its source but have distinct IDs.
const SimulatedSenderPrefix = "payments"

// Sender families partition the simulated Payments messages so the real
// module can take one family over without changing the others.
const (
	FamilyClearing      = "clearing"
	FamilyRefund        = "refund"
	FamilyPlan          = "plan"
	FamilyTouristRefund = "tourist_refund"
)

var senderFamilies = []string{
	FamilyClearing, FamilyRefund, FamilyPlan, FamilyTouristRefund,
}

// SenderFamilies returns the four sender families in their stable order.
func SenderFamilies() []string {
	return append([]string(nil), senderFamilies...)
}

// FamilyForMessage maps a published Payments event type to its sender family.
func FamilyForMessage(eventType string) (string, bool) {
	action, ok := strings.CutPrefix(eventType, TypePrefix)
	if !ok {
		return "", false
	}
	return FamilyForAction(action)
}

// FamilyForAction maps a Payments message action to its sender family.
func FamilyForAction(action string) (string, bool) {
	family, ok := actionFamilies[action]
	return family, ok
}

var actionFamilies = map[string]string{
	ActionPaymentCleared:           FamilyClearing,
	ActionPaymentProblemReported:   FamilyClearing,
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
