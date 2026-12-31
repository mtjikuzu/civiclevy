package countrypack

import (
	"slices"
	"testing"
)

const paymentReportsSetting = "payments.reports"

func paymentReportKinds(m map[string]any) []any {
	return arr(obj(obj(m, "payments"), "reports"), "kinds")
}

func TestReferencePackConfiguresPaymentReportKinds(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"receipts", "refund_claims", "refunds", "payouts", "arrears_and_plans", "refund_ageing", "refund_turnaround", "electronic_share"}
	if got := pack.PaymentReportKinds(); !slices.Equal(got, want) {
		t.Fatalf("payment report kinds = %v, want %v", got, want)
	}
	if !pack.HasPaymentReportKind("refunds") || pack.HasPaymentReportKind("unknown") {
		t.Fatal("pack payment report membership is wrong")
	}
	kinds := pack.PaymentReportKinds()
	kinds[0] = "changed"
	if pack.PaymentReportKinds()[0] != want[0] {
		t.Fatal("PaymentReportKinds returned the pack's own slice")
	}
	var missing *Pack
	if missing.PaymentReportKinds() != nil || missing.HasPaymentReportKind("refunds") {
		t.Fatal("nil pack answered a payment report kind")
	}
}

func TestPaymentsReportsRejectInvalidKinds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"missing section", func(m map[string]any) { delete(obj(m, "payments"), "reports") }},
		{"empty kinds", func(m map[string]any) {
			obj(obj(m, "payments"), "reports")["kinds"] = []any{}
		}},
		{"missing kind", func(m map[string]any) {
			obj(obj(m, "payments"), "reports")["kinds"] = []any{""}
		}},
		{"spaced kind", func(m map[string]any) {
			paymentReportKinds(m)[0] = " receipts "
		}},
		{"uppercase kind", func(m map[string]any) {
			paymentReportKinds(m)[0] = "Receipts"
		}},
		{"duplicate kind", func(m map[string]any) {
			kinds := paymentReportKinds(m)
			obj(obj(m, "payments"), "reports")["kinds"] = append(kinds, kinds[0])
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, paymentReportsSetting, "")
		})
	}
}
