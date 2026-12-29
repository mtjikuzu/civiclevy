package countrypack

import "testing"

func TestReferencePackMapsAgencyPayables(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	for code, want := range pack.Accounting.AgencyPayables {
		got, ok := pack.AgencyPayableAccount(code)
		if !ok || got != want || want != "2310" {
			t.Errorf("AgencyPayableAccount(%q) = %q, %t; want %q, true", code, got, ok, want)
		}
	}
	if len(pack.Accounting.AgencyPayables) == 0 {
		t.Fatal("reference pack maps no agency payables")
	}
	if _, ok := pack.AgencyPayableAccount("unknown"); ok {
		t.Fatal("unknown agency code resolved")
	}
	var missing *Pack
	if _, ok := missing.AgencyPayableAccount("example_agency"); ok {
		t.Fatal("nil pack resolved an agency code")
	}
}

func TestAgencyPayablesAreOptionalAndValidated(t *testing.T) {
	t.Parallel()
	if _, err := loadMutated(t, func(m map[string]any) { delete(obj(m, "accounting"), "agencyPayables") }); err != nil {
		t.Fatalf("absent agencyPayables = %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"empty code", func(m map[string]any) {
			obj(obj(m, "accounting"), "agencyPayables")[""] = "2310"
		}},
		{"spaced code", func(m map[string]any) {
			obj(obj(m, "accounting"), "agencyPayables")["agency code"] = "2310"
		}},
		{"unknown account", func(m map[string]any) {
			obj(obj(m, "accounting"), "agencyPayables")["example_agency"] = "9999"
		}},
		{"asset account", func(m map[string]any) {
			obj(obj(m, "accounting"), "agencyPayables")["example_agency"] = "1010"
		}},
		{"taxpayer liability", func(m map[string]any) {
			for _, raw := range arr(obj(m, "accounting"), "chart") {
				account := raw.(map[string]any)
				if account["code"] == "2310" {
					account["taxpayerLevel"] = true
				}
			}
		}},
		{"inactive liability", func(m map[string]any) {
			for _, raw := range arr(obj(m, "accounting"), "chart") {
				account := raw.(map[string]any)
				if account["code"] == "2310" {
					account["active"] = false
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, "accounting.agencyPayables", "")
		})
	}
}
