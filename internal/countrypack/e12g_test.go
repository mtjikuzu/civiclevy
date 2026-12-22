package countrypack

import "testing"

func TestE12gInvalidMaritalStatusesRefusePack(t *testing.T) {
	t.Parallel()
	const setting = "maritalStatuses"
	for _, codes := range [][]string{nil, {""}, {" "}, {"duplicate", "duplicate"}} {
		_, err := loadMutated(t, func(m map[string]any) {
			var entries []any
			for _, code := range codes {
				entries = append(entries, map[string]any{"code": code})
			}
			set(m, setting, entries)
		})
		assertNamedFailure(t, err, setting, "")
	}
}

func TestE12gSpouseRequirementFollowsPackCode(t *testing.T) {
	t.Parallel()
	code := "partnered"
	pack, err := loadMutated(t, func(m map[string]any) {
		set(m, "maritalStatuses", []any{map[string]any{"code": code, "requiresSpouse": true}})
	})
	if err != nil {
		t.Fatal(err)
	}
	if status, ok := pack.FindMaritalStatus(&code); !ok || !status.RequiresSpouse {
		t.Fatalf("status = %+v, found = %v", status, ok)
	}
	unknown := "married"
	for _, input := range []*string{nil, &unknown} {
		if _, ok := pack.FindMaritalStatus(input); ok {
			t.Fatal("unexpected marital status match")
		}
	}
}
