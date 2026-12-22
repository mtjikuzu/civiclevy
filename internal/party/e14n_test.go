package party

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestE14nAmendmentSelections(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		purpose, start string
		allowed        bool
	}{
		{purposeFull, "", true},
		{PurposeConversion, "", true},
		{purposeLight, "2026-12-15", false},
		{PurposeProfileAmendment, "", false},
		{PurposeProfileAmendment, countrypack.ReasonRequestedStartCompletion, false},
		{PurposeProfileAmendment, "2026-12-15", true},
	} {
		if got := AllowsSelections(tc.purpose, []countrypack.TaxChoice{{Type: "paye", RequestedStart: tc.start}}); got != tc.allowed {
			t.Fatalf("%s start %q allowed=%v", tc.purpose, tc.start, got)
		}
	}
}
