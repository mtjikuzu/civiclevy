package countrypack

import (
	"slices"
	"strings"
	"testing"
)

func TestPackDeclaresPaymentReceiptCredentialFamily(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	if pack.Credential.PaymentReceiptSerialPrefix != "CLPAYRECEIPT" ||
		!slices.Equal(pack.Credential.PaymentReceiptTypes,
			[]string{"VerifiableCredential", "PaymentReceiptCredential"}) {
		t.Fatalf("payment receipt policy = %+v", pack.Credential)
	}
}

func TestCredentialPolicyValidationRulesForPaymentReceipts(t *testing.T) {
	t.Parallel()
	cases := []validationCase{
		{name: "missing payment receipt type", setting: "credential.paymentReceiptTypes", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "paymentReceiptTypes", []any{})
		}},
		{name: "blank payment receipt type", setting: "credential.paymentReceiptTypes", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "paymentReceiptTypes", []any{"VerifiableCredential", " "})
		}},
		{name: "payment receipt types without verifiable", setting: "credential.paymentReceiptTypes", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "paymentReceiptTypes", []any{"PaymentReceiptCredential"})
		}},
		{name: "invalid payment receipt prefix", setting: "credential.paymentReceiptSerialPrefix", notValue: "bad prefix!", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "paymentReceiptSerialPrefix", "bad prefix!")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			if err == nil {
				t.Fatalf("load = nil, want error naming %q", tc.setting)
			}
			if !strings.Contains(err.Error(), tc.setting) {
				t.Fatalf("error %q does not name setting %q", err, tc.setting)
			}
			if tc.notValue != "" && strings.Contains(err.Error(), tc.notValue) {
				t.Fatalf("error %q exposes value %q", err, tc.notValue)
			}
		})
	}
}
