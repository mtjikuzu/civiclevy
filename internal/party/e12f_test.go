package party

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestE12fAgeOnSubmissionDate(t *testing.T) {
	t.Parallel()
	pack := e12aPack(t)
	pack.Subtypes = append(pack.Subtypes, countrypack.Subtype{Code: "junior", Kind: kindIndividual, AllowsMinors: true})
	for _, tc := range []struct {
		name, birth, today, subtype string
		refused, warn               bool
	}{
		{"eve of minimum birthday", "2010-12-16", "2026-12-15", "", true, false},
		{"minimum birthday", "2010-12-16", "2026-12-16", "", false, false},
		{"minors allowed", "2010-12-16", "2026-12-15", "junior", false, false},
		{"unknown cannot exempt", "2010-12-16", "2026-12-15", "unknown", true, false},
		{"still 120", "1905-12-16", "2026-12-15", "", false, false},
		{"turning 121", "1905-12-16", "2026-12-16", "", false, true},
		{"leap day eve", "2012-02-29", "2028-02-28", "", true, false},
		{"leap birthday", "2012-02-29", "2028-02-29", "", false, false},
		{"invalid date handled separately", "1905-02-29", "2026-12-16", "", false, false},
		{"future date handled separately", "2027-01-01", "2026-12-16", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			profile := Profile{BirthDate: &tc.birth}
			if tc.subtype != "" {
				profile.Subtype = &tc.subtype
			}
			got := checkAge(kindIndividual, profile, pack, tc.today)
			if (len(got.invalid) > 0) != tc.refused || (len(got.warnings) > 0) != tc.warn {
				t.Fatalf("age issues = %+v, want refused %t, warning %t", got, tc.refused, tc.warn)
			}
		})
	}
}
