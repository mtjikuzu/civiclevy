package countrypack

import "testing"

func TestE13aRejectInvalidOpeningRules(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(map[string]any){
		"unknown party kind":  func(m map[string]any) { obj(m, "requireSubtype")["other"] = true },
		"missing kind":        func(m map[string]any) { obj(m, "requireSubtype")["individual"] = true; m["subtypes"] = []any{} },
		"missing nationality": func(m map[string]any) { delete(arr(m, "subtypes")[0].(map[string]any), "requiredFields") },
		"unknown document": func(m map[string]any) {
			obj(arr(m, "subtypes")[0].(map[string]any), "documentKinds")["HOME"] = []string{"unknown"}
		},
		"duplicate document": func(m map[string]any) {
			obj(arr(m, "subtypes")[0].(map[string]any), "documentKinds")["HOME"] = []string{"card", "card"}
		},
		"unknown nationality": func(m map[string]any) {
			obj(arr(m, "subtypes")[0].(map[string]any), "documentKinds")["UNKNOWN"] = []string{"card"}
		},
		"empty list": func(m map[string]any) {
			obj(arr(m, "subtypes")[0].(map[string]any), "documentKinds")["HOME"] = []string{}
		},
	} {
		if _, err := loadMutated(t, mutate); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}
