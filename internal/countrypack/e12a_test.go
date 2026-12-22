package countrypack

import (
	"strings"
	"testing"
)

func e12aValidTrustSubtype() map[string]any {
	return map[string]any{
		"code":           "trust",
		"label":          "Example subtype",
		"kind":           "organisation",
		"legalForm":      "company",
		"requiredFields": []any{"/profile/registered_name"},
	}
}

func e12aIndividualSubtype(code string) map[string]any {
	return map[string]any{
		"code":           code,
		"label":          "Example individual subtype",
		"kind":           "individual",
		"requiredFields": []any{"/profile/given_names"},
	}
}

func TestE12aSubtypeLookup(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	pack, err := loadMutated(t, func(m map[string]any) {
		set(m, "subtypes", []any{e12aIndividualSubtype("resident_individual"), e12aIndividualSubtype("sole_proprietor"), e12aValidTrustSubtype()})
	})
	if err != nil {
		t.Fatalf("load pack with subtypes = %v, want nil", err)
	}

	subtype, found := pack.FindSubtype("trust")
	if !found || subtype.Code != "trust" || subtype.LegalForm != "company" {
		t.Fatalf("FindSubtype(trust) = %+v, %v", subtype, found)
	}
	if _, found := pack.FindSubtype("missing_subtype"); found {
		t.Fatal("FindSubtype(missing_subtype) found, want absent")
	}
}

func TestE12aLegalFormISOCode(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	pack, err := loadMutated(t, func(m map[string]any) {
		forms := arr(m, "legalForms")
		for _, raw := range forms {
			form := raw.(map[string]any)
			if form["code"] == "company" {
				set(form, "iso20275", "H0PO")
			}
		}
	})
	if err != nil {
		t.Fatalf("load pack with ISO codes = %v, want nil", err)
	}

	code, found := pack.LegalFormISOCode("company")
	if !found || code != "H0PO" {
		t.Fatalf("LegalFormISOCode(company) = %q, %v, want H0PO true", code, found)
	}
	if _, found := pack.LegalFormISOCode("missing_form"); found {
		t.Fatal("LegalFormISOCode(missing_form) found, want absent")
	}
}

func TestE12aLegalFormISOCodeValidation(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	cases := []struct {
		name string
		code string
	}{
		{name: "too short", code: "H0P"},
		{name: "lowercase", code: "h0po"},
		{name: "punctuation", code: "H0-P"},
		{name: "too long", code: "H0PO1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				setFirstLegalFormISO(m, tc.code)
			})
			assertNamedFailure(t, err, "legalForms", "")
			if !strings.Contains(err.Error(), "ISO 20275") {
				t.Fatalf("error %q does not name ISO 20275", err)
			}
		})
	}
}

func setFirstLegalFormISO(m map[string]any, code string) {
	first := arr(m, "legalForms")[0].(map[string]any)
	set(first, "iso20275", code)
}

func TestE12aSubtypeValidation(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	cases := []struct {
		name    string
		mutate  func(m map[string]any)
		setting string
	}{
		{
			name: "missing label",
			mutate: func(m map[string]any) {
				subtype := e12aValidTrustSubtype()
				set(subtype, "label", "")
				set(m, "subtypes", []any{subtype})
			},
			setting: "subtypes",
		},
		{
			name: "unknown party kind",
			mutate: func(m map[string]any) {
				subtype := e12aValidTrustSubtype()
				set(subtype, "kind", "other")
				set(m, "subtypes", []any{subtype})
			},
			setting: "subtypes",
		},
		{
			name: "unknown residence status",
			mutate: func(m map[string]any) {
				subtype := e12aValidTrustSubtype()
				set(subtype, "residenceStatus", "visitor")
				set(m, "subtypes", []any{subtype})
			},
			setting: "subtypes",
		},
		{
			name: "organisation missing legal form",
			mutate: func(m map[string]any) {
				subtype := e12aValidTrustSubtype()
				delete(subtype, "legalForm")
				set(m, "subtypes", []any{subtype})
			},
			setting: "subtypes",
		},
		{
			name: "legal form on individual subtype",
			mutate: func(m map[string]any) {
				subtype := e12aIndividualSubtype("sole_proprietor")
				set(subtype, "legalForm", "company")
				set(m, "subtypes", []any{subtype})
			},
			setting: "subtypes",
		},
		{
			name: "unknown legal form",
			mutate: func(m map[string]any) {
				subtype := e12aValidTrustSubtype()
				set(subtype, "legalForm", "missing_form")
				set(m, "subtypes", []any{subtype})
			},
			setting: "subtypes",
		},
		{
			name: "unknown required field",
			mutate: func(m map[string]any) {
				subtype := e12aValidTrustSubtype()
				set(subtype, "requiredFields", []any{"/profile/missing"})
				set(m, "subtypes", []any{subtype})
			},
			setting: "subtypes",
		},
		{
			name: "duplicate required field",
			mutate: func(m map[string]any) {
				subtype := e12aValidTrustSubtype()
				set(subtype, "requiredFields", []any{"/profile/registered_name", "/profile/registered_name"})
				set(m, "subtypes", []any{subtype})
			},
			setting: "subtypes",
		},
		{
			name: "duplicate subtype code",
			mutate: func(m map[string]any) {
				set(m, "subtypes", []any{e12aValidTrustSubtype(), e12aValidTrustSubtype()})
			},
			setting: "subtypes",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.mutate)
			assertNamedFailure(t, err, tc.setting, "")
		})
	}
}

func TestE12aValidEmptyISOCode(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	_, err := loadMutated(t, func(m map[string]any) {
		setFirstLegalFormISO(m, "")
	})
	if err != nil {
		t.Fatalf("load pack with empty ISO code = %v, want nil", err)
	}
}

func TestE12aValidSubtypesLoad(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	_, err := loadMutated(t, func(m map[string]any) {
		resident := e12aIndividualSubtype("resident_individual")
		set(resident, "residenceStatus", "resident")
		nonResident := e12aIndividualSubtype("non_resident_individual")
		set(nonResident, "residenceStatus", "non_resident")
		set(m, "subtypes", []any{resident, nonResident, e12aIndividualSubtype("sole_proprietor"), e12aValidTrustSubtype()})
	})
	if err != nil {
		t.Fatalf("load valid subtypes = %v, want nil", err)
	}
}
