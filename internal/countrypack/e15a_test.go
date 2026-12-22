package countrypack

import "testing"

func TestE15aInvalidIdentifierRulesFailAtLoad(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(map[string]any){
		"reserved":  func(k map[string]any) { k[CustomsKind] = k["passport"] },
		"format":    func(k map[string]any) { k["empty"] = map[string]any{} },
		"duplicate": func(k map[string]any) { k["duplicate"] = k["vat_account"] },
		"unknown":   func(k map[string]any) { obj(k, "vat_account")["activationType"] = "absent" },
		"letters":   func(k map[string]any) { obj(k, "passport")["activationType"] = "income_tax" },
		"literal": func(k map[string]any) {
			obj(k, "passport")["format"] = FormatSpec{Segments: []Segment{{Kind: "literal", Literal: "-"}}}
		},
	} {
		_, err := loadMutated(t, func(m map[string]any) { mutate(obj(m, "secondaryIdentifiers")) })
		if err == nil {
			t.Errorf("accepted invalid %s rule", name)
		}
	}
	for _, pattern := range []string{"###", "####--#####", "####/#####", "-#########", "#########-"} {
		_, err := loadMutated(t, func(m map[string]any) { obj(m, "tin")["displayPattern"] = pattern })
		if err == nil {
			t.Errorf("accepted %q", pattern)
		}
	}
}
