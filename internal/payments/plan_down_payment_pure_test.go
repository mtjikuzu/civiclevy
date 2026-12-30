package payments

import (
	"testing"
	"time"
)

func TestPlanDownPaymentOrderLinesUsePositiveShares(t *testing.T) {
	t.Parallel()
	record := planRecord{
		row: storedPlan{
			Reference: "plan-1", AccountReference: "ACC-1", RegistrationReference: "REG-1",
			TaxType: "vat", Currency: "example",
		},
		covers: []storedPlanCover{
			{Ordinal: 1, LiabilityReference: "LI-1", DueDate: "2026-11-01",
				AmountMinor: 100000, DownPaymentMinor: 0},
			{Ordinal: 2, LiabilityReference: "LI-2", DueDate: "2026-12-01",
				AmountMinor: 100000, DownPaymentMinor: 60000},
			{Ordinal: 3, LiabilityReference: "LI-3", DueDate: "2027-01-01",
				AmountMinor: 100000, DownPaymentMinor: 40000},
		},
	}
	lines := planDownPaymentOrderLines(record)
	if len(lines) != 2 {
		t.Fatalf("lines = %+v", lines)
	}
	if lines[0].LineNumber != 1 || lines[0].LiabilityReference != "LI-2" ||
		lines[0].AmountMinor != 60000 || lines[0].AccountReference != "ACC-1" ||
		lines[0].RegistrationReference != "REG-1" || lines[0].TaxType != "vat" ||
		lines[0].Currency != "example" || lines[0].DueDate != "2026-12-01" {
		t.Fatalf("first line = %+v", lines[0])
	}
	if lines[1].LineNumber != 2 || lines[1].LiabilityReference != "LI-3" ||
		lines[1].AmountMinor != 40000 {
		t.Fatalf("second line = %+v", lines[1])
	}
}

func TestPlanDownPaymentValidityUsesPackDays(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if _, _, err := planDownPaymentValidity(nil, now); err == nil {
		t.Fatal("nil pack accepted")
	}
	pack, _ := planTestPack(t)
	pack.Payments.Plans.DownPaymentDays = 0
	if _, _, err := planDownPaymentValidity(pack, now); err == nil {
		t.Fatal("zero down payment days accepted")
	}
	pack.Payments.Plans.DownPaymentDays = 7
	from, until, err := planDownPaymentValidity(pack, now)
	if err != nil || from != "2026-12-15" || until != "2026-12-22" {
		t.Fatalf("validity = %q/%q, %v", from, until, err)
	}
}

func TestPlanDownPaymentOrderAndPartChecks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		row  storedPaymentOrder
		want bool
	}{
		{"composed with plan", storedPaymentOrder{Kind: PaymentOrderKindComposed, PlanReference: "plan-1"}, true},
		{"composed without plan", storedPaymentOrder{Kind: PaymentOrderKindComposed}, false},
		{"plan order", storedPaymentOrder{Kind: PaymentOrderKindPlan, PlanReference: "plan-1"}, false},
		{"blank plan", storedPaymentOrder{Kind: PaymentOrderKindComposed, PlanReference: " "}, false},
	} {
		if got := isPlanDownPaymentOrder(tc.row); got != tc.want {
			t.Errorf("%s = %t, want %t", tc.name, got, tc.want)
		}
	}
	allocated := storedPaymentPartOutcome{State: PaymentPartStateAllocated}
	for _, tc := range []struct {
		name     string
		outcomes []storedPaymentPartOutcome
		want     bool
	}{
		{"empty", nil, false},
		{"all allocated", []storedPaymentPartOutcome{allocated, allocated}, true},
		{"one pending", []storedPaymentPartOutcome{allocated, {State: PaymentPartStatePending}}, false},
		{"held", []storedPaymentPartOutcome{{State: PaymentPartStateHeld}}, false},
	} {
		if got := allPaymentPartsAllocated(tc.outcomes); got != tc.want {
			t.Errorf("%s = %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestPlanDownPaymentReadinessChecks(t *testing.T) {
	t.Parallel()
	allocated := []storedPaymentPartOutcome{{State: PaymentPartStateAllocated}}
	for _, tc := range []struct {
		name    string
		payment storedPayment
		want    bool
	}{
		{"cleared allocated", storedPayment{State: PaymentStateCleared,
			PaymentReference: "order-1", Outcomes: allocated}, true},
		{"received", storedPayment{State: PaymentStateReceived,
			PaymentReference: "order-1", Outcomes: allocated}, false},
		{"blank order", storedPayment{State: PaymentStateCleared, Outcomes: allocated}, false},
		{"pending part", storedPayment{State: PaymentStateCleared, PaymentReference: "order-1",
			Outcomes: []storedPaymentPartOutcome{{State: PaymentPartStatePending}}}, false},
	} {
		if got := downPaymentPaymentReady(tc.payment); got != tc.want {
			t.Errorf("%s = %t, want %t", tc.name, got, tc.want)
		}
	}
	order := storedPaymentOrder{Kind: PaymentOrderKindComposed, PlanReference: "plan-1",
		State: PaymentOrderStateIssued, AmountMinor: 100000}
	payment := storedPayment{AmountMinor: 100000}
	for _, tc := range []struct {
		name    string
		payment storedPayment
		order   storedPaymentOrder
		want    bool
	}{
		{"ready", payment, order, true},
		{"other kind", payment, storedPaymentOrder{Kind: PaymentOrderKindPlan,
			PlanReference: "plan-1", State: PaymentOrderStateIssued, AmountMinor: 100000}, false},
		{"expired", payment, storedPaymentOrder{Kind: PaymentOrderKindComposed,
			PlanReference: "plan-1", State: PaymentOrderStateExpired, AmountMinor: 100000}, false},
		{"amount differs", storedPayment{AmountMinor: 99999}, order, false},
	} {
		if got := downPaymentOrderReady(tc.payment, tc.order); got != tc.want {
			t.Errorf("%s = %t, want %t", tc.name, got, tc.want)
		}
	}
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	before := Plan{Reference: "plan-1", State: PlanStateAwaitingDownPayment, Revision: 3}
	after, err := planDownPaymentActivating(before, at)
	if err != nil || after.State != PlanStateActivating || after.Revision != 4 ||
		!after.UpdatedAt.Equal(at) || before.State != PlanStateAwaitingDownPayment {
		t.Fatalf("activating plan = %+v, %v", after, err)
	}
	if _, err := planDownPaymentActivating(Plan{State: PlanStateDraft}, at); err == nil {
		t.Fatal("draft plan activated from down payment")
	}
	if err := (&PaymentOutcomeConsumer{}).activateDownPaymentPlan(t.Context(), nil, "p", "e", at); err == nil {
		t.Fatal("incomplete consumer activated a plan")
	}
	bad := Plan{Reference: "plan-1", Currency: "example",
		CoveredLiabilities: []PlanCover{{LiabilityReference: "LI-1", Amount: "bad"}}}
	if err := sendDownPaymentActivation(t.Context(), nil, 2, bad, at); err == nil {
		t.Fatal("malformed activation payload was sent")
	}
}

func TestPlanFinancedCoverAmountValidatesShares(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		cover   PlanCover
		want    string
		wantErr bool
	}{
		{"financed", PlanCover{Amount: "5000.00", DownPayment: "1000.00"}, "4000.00", false},
		{"no share", PlanCover{Amount: "5000.00", DownPayment: "0.00"}, "5000.00", false},
		{"blank share", PlanCover{Amount: "5000.00"}, "5000.00", false},
		{"bad amount", PlanCover{Amount: "bad", DownPayment: "0.00"}, "", true},
		{"bad share", PlanCover{Amount: "5000.00", DownPayment: "bad"}, "", true},
		{"share above amount", PlanCover{Amount: "5000.00", DownPayment: "5000.01"}, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := planFinancedCoverAmount("example", 2, tc.cover)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("amount = %q, %v; want %q, error %t", got, err, tc.want, tc.wantErr)
			}
		})
	}
}
