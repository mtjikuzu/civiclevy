package countrypack

import (
	"strings"
	"testing"
)

func TestCredentialPolicyValidationRules(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	cases := []validationCase{
		{name: "oversized verification link", setting: "credential.statusListURL", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "statusListURL", "https://long-registry-subdomain.example/credentials/status")
		}},
		{name: "invalid status endpoint", setting: "credential.statusListURL", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "statusListURL", "http://registry.example/credentials/status")
		}},
		{name: "invalid closure prefix", setting: "credential.deregistrationSerialPrefix", mutate: func(m map[string]any) { set(obj(m, "credential"), "deregistrationSerialPrefix", "!") }},
		{name: "missing closure type", setting: "credential.deregistrationTypes", mutate: func(m map[string]any) { set(obj(m, "credential"), "deregistrationTypes", []any{}) }},
		{name: "invalid notice prefix", setting: "credential.noticeSerialPrefix", mutate: func(m map[string]any) { set(obj(m, "credential"), "noticeSerialPrefix", "!") }},
		{name: "missing notice type", setting: "credential.noticeTypes", mutate: func(m map[string]any) { set(obj(m, "credential"), "noticeTypes", []any{}) }},
		{name: "credential missing issuer", setting: "credential.issuer", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "issuer", " ")
		}},
		{name: "credential missing contexts", setting: "credential.contexts", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "contexts", []any{})
		}},
		{name: "credential blank context", setting: "credential.contexts", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "contexts", []any{" "})
		}},
		{name: "credential missing registration types", setting: "credential.registrationTypes", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "registrationTypes", []any{})
		}},
		{name: "credential blank registration type", setting: "credential.registrationTypes", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "registrationTypes", []any{"VerifiableCredential", " "})
		}},
		{name: "credential registration types without verifiable", setting: "credential.registrationTypes", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "registrationTypes", []any{"TaxpayerRegistrationCredential"})
		}},
		{name: "credential missing tax type types", setting: "credential.taxTypeTypes", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "taxTypeTypes", []any{})
		}},
		{name: "credential blank tax type type", setting: "credential.taxTypeTypes", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "taxTypeTypes", []any{"VerifiableCredential", ""})
		}},
		{name: "credential tax types without verifiable", setting: "credential.taxTypeTypes", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "taxTypeTypes", []any{"TaxTypeRegistrationCredential"})
		}},
		{name: "credential invalid registration serial prefix", setting: "credential.registrationSerialPrefix", notValue: "bad prefix!", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "registrationSerialPrefix", "bad prefix!")
		}},
		{name: "credential invalid tax type serial prefix", setting: "credential.taxTypeSerialPrefix", notValue: "bad prefix!", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "taxTypeSerialPrefix", "bad prefix!")
		}},
		{name: "credential missing key id", setting: "credential.keyId", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "keyId", " ")
		}},
		{name: "credential invalid public key hex", setting: "credential.publicKey", notValue: "zz", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "publicKey", "zz")
		}},
		{name: "credential short public key", setting: "credential.publicKey", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "publicKey", "00")
		}},
		{name: "credential invalid signing seed hex", setting: "credential.signingSeed", notValue: "zz", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "signingSeed", "zz")
		}},
		{name: "credential short signing seed", setting: "credential.signingSeed", mutate: func(m map[string]any) {
			set(obj(m, "credential"), "signingSeed", "00")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_ = t.Context()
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
