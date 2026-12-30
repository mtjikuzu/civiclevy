package countrypack

import (
	"encoding/json"
	"strings"
	"testing"
)

const (
	testBadKind = "unknown_scheme"
	testBadRule = "anything"
)

func TestReferencePackConfiguresPaymentReferencesAndOrders(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	refs := p.Payments.References
	if refs.Kind != ReferenceKindISO11649 || refs.Prefix != "EX" {
		t.Fatalf("references = %+v, want iso11649 with EX prefix", refs)
	}
	if refs.Scheme != refs.Kind || refs.SchemeKind != refs.Kind || refs.Hints["vat"] != "V" {
		t.Fatalf("reference aliases = %+v", refs)
	}
	wantHints := map[string]string{"income_tax": "I", "vat": "V", "paye": "P", "customs_excise": "C"}
	for code, want := range wantHints {
		if got := refs.TaxTypeHints[code]; got != want {
			t.Errorf("hint %s = %q, want %q", code, got, want)
		}
	}
	orders := map[string]PaymentOrderPolicy{
		OrderKindLiability: {AmountRule: AmountRulePartialAllowed, ValidityDays: 0},
		OrderKindComposed:  {AmountRule: AmountRuleExact, ValidityDays: 14},
		OrderKindPlan:      {AmountRule: AmountRulePartialAllowed, ValidityDays: 0},
		OrderKindAdvance:   {AmountRule: AmountRuleOpen, ValidityDays: 0},
		OrderKindAccount:   {AmountRule: AmountRuleOpen, ValidityDays: 0},
		OrderKindNonTax:    {AmountRule: AmountRuleExact, ValidityDays: 0},
	}
	for kind, want := range orders {
		got, ok := p.PaymentOrder(kind)
		if !ok || got.AmountRule != want.AmountRule || got.ValidityDays != want.ValidityDays {
			t.Errorf("order %s = %+v, %t; want %+v", kind, got, ok, want)
		}
	}
	var missing *Pack
	if _, ok := missing.PaymentOrder(OrderKindComposed); ok {
		t.Fatal("nil pack resolved an order policy")
	}
}

func TestPaymentReferencePolicyRejectsUnknownSchemeKindListingKinds(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		obj(obj(m, "payments"), "references")["kind"] = testBadKind
	})
	if err == nil {
		t.Fatal("unknown scheme kind loaded")
	}
	for _, want := range []string{referencesSetting + ".kind", ReferenceKindISO11649, ReferenceKindDomesticMod97} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not contain %q", err, want)
		}
	}
	if strings.Contains(err.Error(), testBadKind) {
		t.Fatalf("error %q exposes the unknown kind", err)
	}
}

func TestPaymentReferencePolicyAcceptsNumericDomesticScheme(t *testing.T) {
	t.Parallel()
	p, err := loadMutated(t, func(m map[string]any) {
		refs := obj(obj(m, "payments"), "references")
		refs["kind"] = ReferenceKindDomesticMod97
		refs["prefix"] = "42"
		refs["taxTypeHints"] = map[string]any{
			"income_tax": "1", "vat": "2", "paye": "3", "customs_excise": "4",
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if p.Payments.References.Kind != ReferenceKindDomesticMod97 {
		t.Fatalf("kind = %q", p.Payments.References.Kind)
	}
}

func TestPaymentReferencePolicyRejectsInvalidSettings(t *testing.T) {
	t.Parallel()
	refs := func(m map[string]any) map[string]any { return obj(obj(m, "payments"), "references") }
	cases := []struct {
		name   string
		mutate func(map[string]any)
		want   string
	}{
		{"missing references", func(m map[string]any) { delete(obj(m, "payments"), "references") }, referencesSetting + ".kind"},
		{"empty prefix", func(m map[string]any) { refs(m)["prefix"] = "" }, referencesSetting + ".prefix"},
		{"lowercase prefix", func(m map[string]any) { refs(m)["prefix"] = "ex" }, referencesSetting + ".prefix"},
		{"punctuation prefix", func(m map[string]any) { refs(m)["prefix"] = "E-X" }, referencesSetting + ".prefix"},
		{"long prefix", func(m map[string]any) {
			refs(m)["prefix"] = strings.Repeat("A", maxISOBodyLength)
		}, referencesSetting + ".prefix"},
		{"letters in domestic", func(m map[string]any) {
			refs(m)["kind"] = ReferenceKindDomesticMod97
			refs(m)["prefix"] = "EX"
		}, referencesSetting + ".prefix"},
		{"empty hints", func(m map[string]any) { refs(m)["taxTypeHints"] = map[string]any{} }, referencesSetting + ".taxTypeHints"},
		{"empty hint", func(m map[string]any) {
			obj(refs(m), "taxTypeHints")["vat"] = ""
		}, referencesSetting + ".taxTypeHints"},
		{"bad hint", func(m map[string]any) {
			obj(refs(m), "taxTypeHints")["vat"] = "v"
		}, referencesSetting + ".taxTypeHints"},
		{"unknown tax type", func(m map[string]any) {
			obj(refs(m), "taxTypeHints")["unknown"] = "U"
		}, referencesSetting + ".taxTypeHints"},
		{"duplicate hint", func(m map[string]any) {
			obj(refs(m), "taxTypeHints")["paye"] = "V"
		}, referencesSetting + ".taxTypeHints"},
		{"long hint", func(m map[string]any) {
			obj(refs(m), "taxTypeHints")["vat"] = strings.Repeat("V", maxISOBodyLength)
		}, referencesSetting + ".taxTypeHints"},
		{"unknown reference setting", func(m map[string]any) { refs(m)["other"] = "x" }, referencesSetting},
		{"wrong reference type", func(m map[string]any) { refs(m)["kind"] = 7 }, referencesSetting},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, tc.want, "")
		})
	}
}

func TestPaymentReferencePolicyAliasesAndErrors(t *testing.T) {
	t.Parallel()
	var refs PaymentReferencesPolicy
	if err := json.Unmarshal([]byte(`{"scheme":"iso11649","prefix":"EX","hints":{"vat":"V"}}`), &refs); err != nil {
		t.Fatal(err)
	}
	if refs.Kind != ReferenceKindISO11649 || refs.SchemeKind != ReferenceKindISO11649 ||
		refs.TaxTypeHints["vat"] != "V" || refs.effectiveKind() != ReferenceKindISO11649 {
		t.Fatalf("aliases = %+v", refs)
	}
	var scheme PaymentReferencesPolicy
	if err := json.Unmarshal([]byte(`{"schemeKind":"domestic_mod97","prefix":"42"}`), &scheme); err != nil {
		t.Fatal(err)
	}
	if scheme.SchemeKind != ReferenceKindDomesticMod97 || scheme.Kind != ReferenceKindDomesticMod97 {
		t.Fatalf("schemeKind = %+v", scheme)
	}
	if err := json.Unmarshal([]byte(`not-json`), &refs); err == nil {
		t.Fatal("malformed references JSON accepted")
	}
	if err := json.Unmarshal([]byte(`{"kind":7}`), &refs); err == nil {
		t.Fatal("non-text kind accepted")
	}
	if refs.effectiveKind() == "" {
		t.Fatal("effectiveKind empty")
	}
	direct := PaymentReferencesPolicy{Scheme: ReferenceKindISO11649}
	if direct.effectiveKind() != ReferenceKindISO11649 {
		t.Fatal("scheme-only kind not effective")
	}
}

func TestPaymentOrderPoliciesRejectInvalidSettings(t *testing.T) {
	t.Parallel()
	orders := func(m map[string]any) map[string]any { return obj(obj(m, "payments"), "orders") }
	order := func(m map[string]any, kind string) map[string]any {
		return obj(orders(m), kind)
	}
	cases := []struct {
		name   string
		mutate func(map[string]any)
		want   string
	}{
		{"missing orders", func(m map[string]any) { delete(obj(m, "payments"), "orders") }, ordersSetting},
		{"empty orders", func(m map[string]any) { obj(m, "payments")["orders"] = map[string]any{} }, ordersSetting},
		{"unknown order kind", func(m map[string]any) {
			orders(m)["other"] = map[string]any{"amountRule": AmountRuleOpen, "validityDays": 0}
		}, ordersSetting},
		{"missing order kind", func(m map[string]any) { delete(orders(m), OrderKindPlan) }, ordersSetting + "." + OrderKindPlan},
		{"unknown amount rule", func(m map[string]any) { order(m, OrderKindComposed)["amountRule"] = testBadRule }, ordersSetting + ".composed.amountRule"},
		{"missing amount rule", func(m map[string]any) { delete(order(m, OrderKindComposed), "amountRule") }, ordersSetting + ".composed.amountRule"},
		{"negative validity", func(m map[string]any) { order(m, OrderKindComposed)["validityDays"] = -1 }, ordersSetting + ".composed.validityDays"},
		{"huge validity", func(m map[string]any) { order(m, OrderKindComposed)["validityDays"] = 10_000_000 }, ordersSetting + ".composed.validityDays"},
		{"unknown order setting", func(m map[string]any) { order(m, OrderKindComposed)["other"] = 1 }, ordersSetting},
		{"wrong order type", func(m map[string]any) { order(m, OrderKindComposed)["validityDays"] = "14" }, ordersSetting},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, tc.want, "")
		})
	}
}

func TestPaymentOrderPolicyUnknownRuleListsRules(t *testing.T) {
	t.Parallel()
	_, err := loadMutated(t, func(m map[string]any) {
		obj(obj(obj(m, "payments"), "orders"), OrderKindComposed)["amountRule"] = testBadRule
	})
	if err == nil {
		t.Fatal("unknown amount rule loaded")
	}
	for _, want := range []string{ordersSetting + ".composed.amountRule", AmountRuleExact, AmountRulePartialAllowed, AmountRuleOpen} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not contain %q", err, want)
		}
	}
}

func TestPaymentOrderPolicyOverridesAndAliasesLoad(t *testing.T) {
	t.Parallel()
	p, err := loadMutated(t, func(m map[string]any) {
		orders := obj(obj(m, "payments"), "orders")
		orders[OrderKindComposed] = map[string]any{"rule": AmountRuleOpen, "days": 30}
		delete(orders, OrderKindAccount)
		orders[OrderKindAccount] = map[string]any{"amountRule": AmountRuleExact, "validityDays": 7}
	})
	if err != nil {
		t.Fatal(err)
	}
	composed, _ := p.PaymentOrder(OrderKindComposed)
	account, _ := p.PaymentOrder(OrderKindAccount)
	if composed.AmountRule != AmountRuleOpen || composed.ValidityDays != 30 ||
		account.AmountRule != AmountRuleExact || account.ValidityDays != 7 {
		t.Fatalf("orders = %+v, %+v", composed, account)
	}
	var order PaymentOrderPolicy
	if err := json.Unmarshal([]byte(`{"rule":"exact","days":-2}`), &order); err != nil {
		t.Fatal(err)
	}
	if order.effectiveAmountRule() != AmountRuleExact || order.effectiveValidityDays() != -2 {
		t.Fatalf("aliases = %+v", order)
	}
	if err := json.Unmarshal([]byte(`not-json`), &order); err == nil {
		t.Fatal("malformed order JSON accepted")
	}
	if err := json.Unmarshal([]byte(`{"amountRule":3}`), &order); err == nil {
		t.Fatal("non-text amount rule accepted")
	}
}
