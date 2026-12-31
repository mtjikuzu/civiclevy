package countrypack

import (
	"strings"
	"testing"
)

func TestReferencePackBankReconciliationPolicy(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	policy := p.Accounting.BankReconciliation
	if policy.DateToleranceDays != 3 || policy.AmountTolerance.String() != "0.01" ||
		policy.Frequency != "weekly" || !policy.BankReturnVerifies {
		t.Fatalf("bank reconciliation policy = %+v", policy)
	}
}

func TestBankReturnVerificationDefaultsOffWithoutKey(t *testing.T) {
	t.Parallel()
	p, err := loadMutated(t, func(m map[string]any) {
		delete(obj(obj(m, "accounting"), "bankReconciliation"), "bankReturnVerifies")
	})
	if err != nil || p.Accounting.BankReconciliation.BankReturnVerifies {
		t.Fatalf("missing switch = %+v, %v", p, err)
	}
}

func TestBankReconciliationPolicyValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		field string
		value any
	}{
		{name: "negative date tolerance", field: "dateToleranceDays", value: -1},
		{name: "large date tolerance", field: "dateToleranceDays", value: 367},
		{name: "excess amount precision", field: "amountTolerance", value: "0.001"},
		{name: "unknown frequency", field: "frequency", value: "hourly"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				obj(obj(m, "accounting"), "bankReconciliation")[tc.field] = tc.value
			})
			if err == nil || !strings.Contains(err.Error(), reconciliationSetting) {
				t.Fatalf("expected %s error, got %v", reconciliationSetting, err)
			}
		})
	}
}
