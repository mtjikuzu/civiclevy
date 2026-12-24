package countrypack

import (
	"slices"
	"strings"
	"testing"
)

func TestPackDeclaresFilingReceiptCredentialFamilies(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	if pack.Credential.FilingReceiptSerialPrefix != "CLRECEIPT" ||
		!slices.Equal(pack.Credential.FilingReceiptTypes, []string{"VerifiableCredential", "FilingReceiptCredential"}) {
		t.Fatalf("filing receipt policy = %+v", pack.Credential)
	}
	if pack.Credential.FactOfFilingReceiptSerialPrefix != "CLFACTOF" ||
		!slices.Equal(pack.Credential.FactOfFilingReceiptTypes, []string{"VerifiableCredential", "FactOfFilingReceiptCredential"}) {
		t.Fatalf("fact of filing receipt policy = %+v", pack.Credential)
	}
}

func TestCredentialPolicyValidationRulesForFilingReceipts(t *testing.T) {
	t.Parallel()
	cases := []validationCase{
		{name: "missing filing receipt type", setting: "credential.filingReceiptTypes", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "filingReceiptTypes", []any{})
		}},
		{name: "blank filing receipt type", setting: "credential.filingReceiptTypes", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "filingReceiptTypes", []any{"VerifiableCredential", " "})
		}},
		{name: "filing receipt types without verifiable", setting: "credential.filingReceiptTypes", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "filingReceiptTypes", []any{"FilingReceiptCredential"})
		}},
		{name: "invalid filing receipt prefix", setting: "credential.filingReceiptSerialPrefix", notValue: "bad prefix!", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "filingReceiptSerialPrefix", "bad prefix!")
		}},
		{name: "missing fact of filing receipt type", setting: "credential.factOfFilingReceiptTypes", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "factOfFilingReceiptTypes", []any{})
		}},
		{name: "fact of filing receipt types without verifiable", setting: "credential.factOfFilingReceiptTypes", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "factOfFilingReceiptTypes", []any{"FactOfFilingReceiptCredential"})
		}},
		{name: "invalid fact of filing receipt prefix", setting: "credential.factOfFilingReceiptSerialPrefix", notValue: "bad prefix!", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "factOfFilingReceiptSerialPrefix", "bad prefix!")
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
