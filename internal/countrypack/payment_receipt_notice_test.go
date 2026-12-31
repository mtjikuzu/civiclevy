package countrypack

import (
	"strings"
	"testing"
)

func TestPaymentReceiptedTemplateRendersSMSVerificationDetails(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	family := pack.Notices[NoticePaymentReceipted]
	tmpl, ok := family.Active("en", "2026-06-15")["sms"]
	if !ok || tmpl.Version == 0 {
		t.Fatalf("payment_receipted sms template missing: %+v", family)
	}
	fields := map[string]string{
		"receipt_reference": "payment-receipt-000001", "amount": "125.25",
		"currency": "example", "payment_reference": "PAY-1",
		"verification_url": "https://registry.example/api/v1/payment-receipts/payment-receipt-000001/verification",
	}
	body := family.Render(tmpl, fields)
	for _, key := range []string{"receipt_reference", "amount", "currency", "payment_reference", "verification_url"} {
		if !strings.Contains(body, fields[key]) {
			t.Errorf("rendered SMS %q does not contain %s=%q", body, key, fields[key])
		}
	}
}

func TestPaymentReceiptedPackRequiresSMSTemplate(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		family := obj(obj(m, noticeSetting), NoticePaymentReceipted)
		templates := arr(family, "templates")
		family["templates"] = []any{templates[0]}
	})
	if err == nil || !strings.Contains(err.Error(), noticeSetting+"."+NoticePaymentReceipted) {
		t.Fatalf("pack without SMS receipt template err = %v", err)
	}
}
