package countrypack

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/approval"
)

const paymentsApprovalSchedule = `{
  "refund_claim": {"bands": [
    {"from": "0", "until": "50000.00", "chain": [{"role": "refund_approver", "minimum": 1}]},
    {"from": "50000.00", "chain": [
      {"role": "refund_approver", "minimum": 1},
      {"role": "supervisor", "minimum": 1}
    ]}
  ]}
}`

func loadPaymentsApprovals(t *testing.T, raw string) (*Pack, error) {
	t.Helper()
	return loadMutated(t, func(m map[string]any) {
		obj(m, "payments")["approvals"] = json.RawMessage(raw)
	})
}

func TestPaymentsApprovalSelectsBandAndRequiresNextLevel(t *testing.T) {
	t.Parallel()
	p, err := loadPaymentsApprovals(t, paymentsApprovalSchedule)
	if err != nil {
		t.Fatal(err)
	}
	review, err := p.PaymentsApproval("refund_claim")
	if err != nil {
		t.Fatal(err)
	}
	amount, err := p.Money("60000.00")
	if err != nil {
		t.Fatal(err)
	}
	review.Amount = &amount
	review.Maker = "maker"
	progress, err := review.Evaluate([]approval.Vote{
		{Signer: "first", Role: "refund_approver"},
	})
	if err != nil || progress.Complete || progress.NextRole != "supervisor" || progress.Remaining != 1 {
		t.Fatalf("progress = %+v, %v; want supervisor remaining", progress, err)
	}
}

func TestReferencePackConfiguresPaymentsApprovals(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	review, err := p.PaymentsApproval("refund_claim")
	if err != nil {
		t.Fatal(err)
	}
	amount, err := p.Money("60000.00")
	if err != nil {
		t.Fatal(err)
	}
	review.Amount = &amount
	review.Maker = "maker"
	progress, err := review.Evaluate([]approval.Vote{
		{Signer: "first", Role: "refund_approver"},
	})
	if err != nil || progress.Complete || progress.NextRole != "supervisor" {
		t.Fatalf("reference progress = %+v, %v", progress, err)
	}
	if _, err := p.PaymentsApproval("unknown"); err == nil {
		t.Fatal("unknown payments approval kind accepted")
	}
}

func TestPaymentsApprovalsAreOptionalAndValidated(t *testing.T) {
	t.Parallel()
	p, err := loadMutated(t, func(m map[string]any) {
		delete(obj(m, "payments"), "approvals")
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.PaymentsApproval("refund_claim"); err == nil {
		t.Fatal("unconfigured payments approval kind accepted")
	}
	for name, raw := range map[string]string{
		"unknown role": `{"refund_claim":{"chain":[{"role":"unknown","minimum":1}]}}`,
		"blank kind":   `{" ":{"chain":[{"role":"refund_approver","minimum":1}]}}`,
		"empty":        `{"refund_claim":{}}`,
		"bad band":     `{"refund_claim":{"bands":[{"from":"-1","chain":[{"role":"refund_approver","minimum":1}]}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := loadPaymentsApprovals(t, raw)
			if err == nil || !strings.Contains(err.Error(), "payments.approvals") {
				t.Fatalf("load %s = %v, want payments.approvals failure", raw, err)
			}
		})
	}
}
