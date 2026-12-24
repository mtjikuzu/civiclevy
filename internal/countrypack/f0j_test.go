package countrypack

import (
	"slices"
	"testing"
)

func filingReturnType(m map[string]any, code string) map[string]any {
	for _, raw := range arr(obj(m, "filing"), "returnTypes") {
		rt := raw.(map[string]any)
		if rt["code"] == code {
			return rt
		}
	}
	panic("missing return type " + code)
}

func TestF0jReferencePackDeclaresReturnTypesAndVATDueDay(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	if len(pack.Filing.ReturnTypes) != 4 {
		t.Fatalf("return type count = %d, want 4", len(pack.Filing.ReturnTypes))
	}
	rt, ok := pack.ReturnType("vat_monthly")
	if !ok {
		t.Fatal("reference pack has no vat_monthly return type")
	}
	if rt.TaxType != TaxTypeVAT || !slices.Equal(rt.Cadences, []string{FrequencyMonthly}) ||
		rt.Opens != ReturnOpenPeriodEnd {
		t.Fatalf("vat_monthly = %+v", rt)
	}
	wantRule := DueRule{Kind: DueRuleDayOfFollowingMonth, Day: pack.Taxes.VAT.DueDay}
	if rt.DueRule != wantRule {
		t.Fatalf("vat_monthly due rule = %+v, want %+v", rt.DueRule, wantRule)
	}
	if _, ok := pack.ReturnType("unknown"); ok {
		t.Fatal("unknown return type found")
	}
	if _, ok := (*Pack)(nil).ReturnType("vat_monthly"); ok {
		t.Fatal("nil pack found a return type")
	}
}

func TestF0jStartupFailsWhenScheduledTaxTypeHasNoReturnType(t *testing.T) {
	t.Parallel()
	t.Run("removing vat_monthly names vat", func(t *testing.T) {
		t.Parallel()
		_, err := loadMutated(t, func(m map[string]any) {
			filing := obj(m, "filing")
			types := arr(filing, "returnTypes")
			set(filing, "returnTypes", slices.DeleteFunc(types, func(raw any) bool {
				return raw.(map[string]any)["code"] == "vat_monthly"
			}))
		})
		assertNamedFailure(t, err, "filing.returnTypes.vat", "")
	})
	t.Run("new scheduled type names the tax type", func(t *testing.T) {
		t.Parallel()
		_, err := loadMutated(t, func(m map[string]any) {
			taxes := obj(m, "taxes")
			taxes["types"] = append(arr(taxes, "types"), map[string]any{
				"code": "excise", "label": "Excise", "scheduled": true, "frequency": "monthly",
				"eligibility": "customs_excise", "provisional": false,
				"prerequisites": []any{}, "companions": []any{}, "independentMoves": []any{"suspended", "active", "closed"},
			})
		})
		assertNamedFailure(t, err, "filing.returnTypes.excise", "")
	})
}

func TestF0jStartupFailsWhenVATDueDayDisagrees(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		rule  map[string]any
		value int
	}{
		{name: "different day", rule: map[string]any{"kind": DueRuleDayOfFollowingMonth, "day": 21}},
		{name: "different kind", rule: map[string]any{"kind": DueRuleDaysAfterPeriodEnd, "days": 20}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				set(filingReturnType(m, "vat_monthly"), "dueRule", tc.rule)
			})
			assertNamedFailure(t, err, "taxes.vat.dueDay", "")
		})
	}
}

func TestF0jReturnTypeRulesRejectInvalidSettings(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		setting string
		mutate  func(m map[string]any)
	}{
		{name: "missing return types list", setting: "filing.returnTypes", mutate: func(m map[string]any) {
			set(obj(m, "filing"), "returnTypes", []any{})
		}},
		{name: "duplicate return type code", setting: "filing.returnTypes", mutate: func(m map[string]any) {
			filing := obj(m, "filing")
			rt := filingReturnType(m, "vat_monthly")
			set(filing, "returnTypes", append(arr(filing, "returnTypes"), rt))
		}},
		{name: "missing return type code", setting: "filing.returnTypes", mutate: func(m map[string]any) {
			set(filingReturnType(m, "paye_monthly"), "code", "")
		}},
		{name: "unknown tax type", setting: "filing.returnTypes.vat_monthly", mutate: func(m map[string]any) {
			set(filingReturnType(m, "vat_monthly"), "taxType", "unknown")
		}},
		{name: "unscheduled tax type", setting: "filing.returnTypes.vat_monthly", mutate: func(m map[string]any) {
			set(filingReturnType(m, "vat_monthly"), "taxType", "customs_excise")
		}},
		{name: "missing cadences", setting: "filing.returnTypes.vat_monthly.cadences", mutate: func(m map[string]any) {
			set(filingReturnType(m, "vat_monthly"), "cadences", []any{})
		}},
		{name: "unknown cadence", setting: "filing.returnTypes.vat_monthly.cadences", mutate: func(m map[string]any) {
			set(filingReturnType(m, "vat_monthly"), "cadences", []any{"weekly"})
		}},
		{name: "non-recurring cadence", setting: "filing.returnTypes.vat_monthly.cadences", mutate: func(m map[string]any) {
			set(filingReturnType(m, "vat_monthly"), "cadences", []any{"non_regular"})
		}},
		{name: "duplicate cadence", setting: "filing.returnTypes.vat_monthly.cadences", mutate: func(m map[string]any) {
			set(filingReturnType(m, "vat_monthly"), "cadences", []any{"monthly", "monthly"})
		}},
		{name: "cadence not served by tax type", setting: "filing.returnTypes.vat_monthly.cadences", mutate: func(m map[string]any) {
			set(filingReturnType(m, "vat_monthly"), "cadences", []any{"annual"})
		}},
		{name: "unknown window opening", setting: "filing.returnTypes.vat_monthly.opens", mutate: func(m map[string]any) {
			set(filingReturnType(m, "vat_monthly"), "opens", "later")
		}},
		{name: "unknown due rule kind", setting: "filing.returnTypes.vat_monthly.dueRule", mutate: func(m map[string]any) {
			set(filingReturnType(m, "vat_monthly"), "dueRule", map[string]any{"kind": "weekly"})
		}},
		{name: "following month day zero", setting: "filing.returnTypes.vat_monthly.dueRule", mutate: func(m map[string]any) {
			set(filingReturnType(m, "vat_monthly"), "dueRule", map[string]any{"kind": DueRuleDayOfFollowingMonth, "day": 0})
		}},
		{name: "following month day above bound", setting: "filing.returnTypes.vat_monthly.dueRule", mutate: func(m map[string]any) {
			set(filingReturnType(m, "vat_monthly"), "dueRule", map[string]any{"kind": DueRuleDayOfFollowingMonth, "day": 32})
		}},
		{name: "following month with unused days", setting: "filing.returnTypes.vat_monthly.dueRule", mutate: func(m map[string]any) {
			set(filingReturnType(m, "vat_monthly"), "dueRule", map[string]any{"kind": DueRuleDayOfFollowingMonth, "day": 20, "days": 1})
		}},
		{name: "days after period end zero", setting: "filing.returnTypes.vat_monthly.dueRule", mutate: func(m map[string]any) {
			set(filingReturnType(m, "vat_monthly"), "dueRule", map[string]any{"kind": DueRuleDaysAfterPeriodEnd, "days": 0})
		}},
		{name: "days after period end above bound", setting: "filing.returnTypes.vat_monthly.dueRule", mutate: func(m map[string]any) {
			set(filingReturnType(m, "vat_monthly"), "dueRule", map[string]any{"kind": DueRuleDaysAfterPeriodEnd, "days": 367})
		}},
		{name: "days after period end with unused day", setting: "filing.returnTypes.vat_monthly.dueRule", mutate: func(m map[string]any) {
			set(filingReturnType(m, "vat_monthly"), "dueRule", map[string]any{"kind": DueRuleDaysAfterPeriodEnd, "days": 10, "day": 1})
		}},
		{name: "months after period end zero", setting: "filing.returnTypes.vat_monthly.dueRule", mutate: func(m map[string]any) {
			set(filingReturnType(m, "vat_monthly"), "dueRule", map[string]any{"kind": DueRuleMonthsAfterPeriodEnd, "months": 0, "day": 1})
		}},
		{name: "months after period end above bound", setting: "filing.returnTypes.vat_monthly.dueRule", mutate: func(m map[string]any) {
			set(filingReturnType(m, "vat_monthly"), "dueRule", map[string]any{"kind": DueRuleMonthsAfterPeriodEnd, "months": 25, "day": 1})
		}},
		{name: "months after period end missing day", setting: "filing.returnTypes.vat_monthly.dueRule", mutate: func(m map[string]any) {
			set(filingReturnType(m, "vat_monthly"), "dueRule", map[string]any{"kind": DueRuleMonthsAfterPeriodEnd, "months": 6, "day": 0})
		}},
		{name: "months after period end with unused days", setting: "filing.returnTypes.vat_monthly.dueRule", mutate: func(m map[string]any) {
			set(filingReturnType(m, "vat_monthly"), "dueRule", map[string]any{"kind": DueRuleMonthsAfterPeriodEnd, "months": 6, "day": 30, "days": 1})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, tc.setting, "")
		})
	}
}
