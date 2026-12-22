package countrypack

import "testing"

func TestE15fInvalidDetailPoliciesFailAtLoad(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		index int
		key   string
		value any
	}{
		{2, "payroll", PayrollRules{0, 20}},
		{2, "payroll", PayrollRules{2, 1}},
		{2, "payroll", PayrollRules{1, 32}},
		{0, "payroll", PayrollRules{1, 31}},
		{0, "income", IncomeRules{}},
		{0, "income", IncomeRules{Sources: []string{"wages", "wages"}, Categories: map[string]IncomeCategory{"a": {}}}},
	} {
		_, err := loadMutated(t, func(m map[string]any) { arr(obj(m, "taxes"), "types")[tc.index].(map[string]any)[tc.key] = tc.value })
		if err == nil {
			t.Fatalf("accepted %s %+v", tc.key, tc.value)
		}
	}
	for _, c := range []IncomeCategory{{Subtype: "unknown"}, {Subtype: "diplomat"}, {LegalForm: "bad"}, {MinimumPartners: new(int)}, {Subtype: "sole_proprietor", RequireLicence: true}} {
		_, err := loadMutated(t, func(m map[string]any) {
			income := obj(arr(obj(m, "taxes"), "types")[0].(map[string]any), "income")
			obj(income, "categories")["extra"] = c
		})
		if err == nil {
			t.Fatalf("accepted category %+v", c)
		}
	}
}
