package accountingcontract

import "testing"

func TestInvalidEventCannotBeAppended(t *testing.T) {
	t.Parallel()
	if err := appendOutbox(t.Context(), nil, OutboxEvent{}); err == nil {
		t.Fatal("appendOutbox invalid event = nil, want error")
	}
}

func TestAccountingActionsRequireTheirOwnVersionedSchema(t *testing.T) {
	t.Parallel()
	for action, schema := range map[string]string{
		"account_balance_changed":      "AccountBalanceChanged",
		"liability_settlement_changed": "LiabilitySettlementChanged",
		"period_closed":                "PeriodClosed",
		"fiscal_year_closed":           "FiscalYearClosed",
		"payment_reversed":             "PaymentReversed",
		"instruction_applied":          "InstructionApplied",
		"payment_problem_closed":       "PaymentProblemClosed",
		"refund_reserved":              "RefundReserved",
		"refund_ready":                 "RefundReady",
		"refund_settled":               "RefundSettled",
		"refund_returned":              "RefundReturned",
		"refund_offset_applied":        "RefundOffsetApplied",
		"plan_booked":                  "PlanBooked",
		"plan_settled":                 "PlanSettled",
		"plan_unwound":                 "PlanUnwound",
		"arrears_escalated":            "ArrearsEscalated",
	} {
		if got := expectedSchema(action); got != schema {
			t.Errorf("%s schema = %s, want %s", action, got, schema)
		}
	}
}
