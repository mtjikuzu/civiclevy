package countrypack

import "testing"

func TestOwnershipRulesRejectInvalidPack(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(map[string]any){
		"missing form": func(m map[string]any) { delete(m, "company") },
		"trust only":   func(m map[string]any) { obj(m, "company")["roles"] = []string{"settlor"} },
		"entity only":  func(m map[string]any) { obj(m, "trust")["roles"] = []string{"director"} },
		"unknown":      func(m map[string]any) { obj(m, "company")["roles"] = []string{"unknown"} },
		"duplicate":    func(m map[string]any) { obj(m, "trust")["roles"] = []string{"trustee", "trustee"} },
		"bad minimum": func(m map[string]any) {
			obj(m, "company")["requirements"] = []any{map[string]any{"roles": []string{"director"}, "minimum": -1}}
		},
		"impossible minimum": func(m map[string]any) {
			obj(m, "partnership")["requirements"] = []any{map[string]any{"roles": []string{"director"}, "minimum": 1}}
		},
		"officer": func(m map[string]any) { obj(m, "company")["officers"] = []string{"unknown"} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) { mutate(obj(m, "ownershipByForm")) })
			assertNamedFailure(t, err, "ownershipByForm", "")
		})
	}
}
