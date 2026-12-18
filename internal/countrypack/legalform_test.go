package countrypack

import (
	"strings"
	"testing"
)

func e2cPackBytes(t *testing.T) *Pack {
	t.Helper()
	pack, err := loadMutated(t, func(m map[string]any) {
		forms := append(arr(m, "legalForms"),
			map[string]any{"code": "trust", "label": "Trust", "iso20275": "", "issuers": []any{"HOME", "AWAY"}},
			map[string]any{"code": "private_company", "label": "Private Company", "iso20275": "", "issuers": []any{"HOME", "AWAY"}},
		)
		set(m, "legalForms", forms)
		set(m, "legalFormTransitions", []any{
			map[string]any{"from": "trust", "to": "private_company", "allowed": false, "rule": "legal_form.trust_private_company_block"},
			map[string]any{"from": "trust", "to": "*", "allowed": false, "rule": "legal_form.trust_locked"},
			map[string]any{"from": "*", "to": "trust", "allowed": false, "rule": "legal_form.into_trust_blocked"},
			map[string]any{"from": "company", "to": "cooperative", "allowed": true, "rule": "legal_form.cooperative_conversion"},
		})
		taxes := obj(m, "taxes")
		types := arr(taxes, "types")
		for _, raw := range types {
			taxType := raw.(map[string]any)
			switch taxType["code"] {
			case TaxTypeIncome:
				set(taxType, "legalForms", []any{"company", "cooperative", "trust"})
			case TaxTypePAYE:
				set(taxType, "legalForms", []any{"cooperative"})
			}
		}
	})
	if err != nil {
		t.Fatalf("load E2c pack fixture: %v", err)
	}
	return pack
}

func TestE2cTransitionMatrixEvaluation(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	pack := e2cPackBytes(t)
	cases := []struct {
		name        string
		from        string
		to          string
		wantAllowed bool
		wantRule    string
	}{
		{name: "exact prohibited trust to private company", from: "trust", to: "private_company",
			wantAllowed: false, wantRule: "legal_form.trust_private_company_block"},
		{name: "wildcard source prohibited trust to company", from: "trust", to: "company",
			wantAllowed: false, wantRule: "legal_form.trust_locked"},
		{name: "wildcard target prohibited company to trust", from: "company", to: "trust",
			wantAllowed: false, wantRule: "legal_form.into_trust_blocked"},
		{name: "explicit allowed company to cooperative", from: "company", to: "cooperative",
			wantAllowed: true, wantRule: "legal_form.cooperative_conversion"},
		{name: "default allowed company to private company", from: "company", to: "private_company",
			wantAllowed: true, wantRule: "legal_form.transition.company.private_company"},
		{name: "default allowed cooperative to company", from: "cooperative", to: "company",
			wantAllowed: true, wantRule: "legal_form.transition.cooperative.company"},
		{name: "no-op transition allowed", from: "trust", to: "trust",
			wantAllowed: true, wantRule: "legal_form.transition.trust.trust"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			decision := pack.EvaluateLegalFormTransition(tc.from, tc.to)
			if decision.From != tc.from || decision.To != tc.to ||
				decision.Allowed != tc.wantAllowed || decision.Rule != tc.wantRule ||
				decision.PackVersion != pack.Edition {
				t.Fatalf("decision = %+v, want allowed=%v rule=%q pack=%q",
					decision, tc.wantAllowed, tc.wantRule, pack.Edition)
			}
		})
	}
}

func TestE2cTaxTypeEligibilityGuards(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	pack := e2cPackBytes(t)
	cases := []struct {
		name      string
		code      string
		form      string
		wantAllow bool
	}{
		{name: "restricted type allowed on listed form", code: TaxTypeIncome, form: "company", wantAllow: true},
		{name: "restricted type refused on target form", code: TaxTypeIncome, form: "private_company", wantAllow: false},
		{name: "unrestricted type allowed on any form", code: TaxTypeVAT, form: "private_company", wantAllow: true},
		{name: "unknown type is not invalidated", code: "unknown_type", form: "private_company", wantAllow: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := pack.TaxTypeAllowedForLegalForm(tc.code, tc.form); got != tc.wantAllow {
				t.Fatalf("TaxTypeAllowedForLegalForm(%q, %q) = %v, want %v",
					tc.code, tc.form, got, tc.wantAllow)
			}
		})
	}

	invalidated := pack.InvalidatedTaxTypes([]string{"vat", "paye", "income_tax"}, "private_company")
	if len(invalidated) != 2 || invalidated[0] != "income_tax" || invalidated[1] != "paye" {
		t.Fatalf("invalidated types = %v, want sorted [income_tax paye]", invalidated)
	}
	if none := pack.InvalidatedTaxTypes([]string{"vat", "income_tax"}, "company"); len(none) != 0 {
		t.Fatalf("invalidated types for allowed target = %v, want none", none)
	}
}

func TestE2cPackValidationRejectsInvalidLegalFormRules(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	valid := func(m map[string]any) {
		m["legalForms"] = append(arr(m, "legalForms"),
			map[string]any{"code": "trust", "label": "Trust", "iso20275": "", "issuers": []any{"HOME"}},
			map[string]any{"code": "private_company", "label": "Private Company", "iso20275": "", "issuers": []any{"HOME"}},
		)
	}
	if _, err := loadMutated(t, valid); err != nil {
		t.Fatalf("valid legal forms pack = %v, want nil", err)
	}

	cases := []struct {
		name    string
		mutate  func(m map[string]any)
		setting string
	}{
		{
			name: "unknown source legal form",
			mutate: func(m map[string]any) {
				set(m, "legalFormTransitions", []any{
					map[string]any{"from": "missing_source", "to": "company", "allowed": false},
				})
			},
			setting: "legalFormTransitions",
		},
		{
			name: "missing transition target",
			mutate: func(m map[string]any) {
				set(m, "legalFormTransitions", []any{
					map[string]any{"from": "trust", "to": "", "allowed": false},
				})
			},
			setting: "legalFormTransitions",
		},
		{
			name: "duplicate transition",
			mutate: func(m map[string]any) {
				set(m, "legalFormTransitions", []any{
					map[string]any{"from": "trust", "to": "private_company", "allowed": false},
					map[string]any{"from": "trust", "to": "private_company", "allowed": true},
				})
			},
			setting: "legalFormTransitions",
		},
		{
			name: "unknown tax type legal form restriction",
			mutate: func(m map[string]any) {
				taxType := arr(obj(m, "taxes"), "types")[0].(map[string]any)
				set(taxType, "legalForms", []any{"missing_form"})
			},
			setting: "taxes.types",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				valid(m)
				tc.mutate(m)
			})
			if err == nil {
				t.Fatalf("load = nil, want validation error naming %q", tc.setting)
			}
			if !strings.Contains(err.Error(), tc.setting) {
				t.Fatalf("error %q does not name setting %q", err, tc.setting)
			}
			if strings.Contains(err.Error(), "missing_") {
				t.Fatalf("error %q exposes value", err)
			}
		})
	}
}
