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
