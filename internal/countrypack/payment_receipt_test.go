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

func TestPackDeclaresReceiptCopyReasons(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	if !pack.HasReceiptCopyReason("taxpayer_request") || !pack.HasReceiptCopyReason("office_error") ||
		pack.HasReceiptCopyReason("unknown_reason") {
		t.Fatalf("receipt copy reasons = %v", pack.Payments.ReceiptCopyReasons)
	}
	var nilPack *Pack
	if nilPack.HasReceiptCopyReason("taxpayer_request") {
		t.Fatal("nil pack accepted a receipt copy reason")
	}
	absent, err := loadMutated(t, func(m map[string]any) {
		delete(obj(m, "payments"), "receiptCopyReasons")
	})
	if err != nil || absent.HasReceiptCopyReason("taxpayer_request") {
		t.Fatalf("absent receipt copy reasons = %v, %v", absent, err)
	}
}

func TestReceiptCopyReasonValidationRules(t *testing.T) {
	t.Parallel()
	cases := []validationCase{
		{name: "invalid code", setting: "payments.receiptCopyReasons", notValue: "Taxpayer Request",
			mutate: func(m map[string]any) {
				set(obj(m, "payments"), "receiptCopyReasons", []any{"Taxpayer Request"})
			}},
		{name: "duplicate code", setting: "payments.receiptCopyReasons",
			mutate: func(m map[string]any) {
				set(obj(m, "payments"), "receiptCopyReasons", []any{"taxpayer_request", "taxpayer_request"})
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			if err == nil || !strings.Contains(err.Error(), tc.setting) {
				t.Fatalf("load error = %v, want setting %q", err, tc.setting)
			}
			if tc.notValue != "" && strings.Contains(err.Error(), tc.notValue) {
				t.Fatalf("error %q exposes value %q", err, tc.notValue)
			}
		})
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
