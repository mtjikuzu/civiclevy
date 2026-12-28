package party

import (
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func e10aPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	return pack
}

func e10aIssues(p Profile, pack *countrypack.Pack) []FieldIssue {
	issues := issueList{}
	validateAccreditation(&p, pack, &issues)
	return issueSlice(issues)
}

func TestE10aValidateAccreditationTable(t *testing.T) {
	t.Parallel()
	pack := e10aPack(t)
	number := "FA-2026-0001"
	from := "2026-05-01"
	until := "2026-08-01"
	scope := "income_tax"
	subtype := "mission"
	badScope := "treaty_rights"
	badDate := "2026-13-01"
	blank := "   "
	noPolicy := "private_company"
	tooLong := strings.Repeat("x", 65)

	valid := Profile{Subtype: &subtype, AccreditationNumber: &number,
		AccreditationValidFrom: &from, AccreditationValidUntil: &until, ExemptionScope: &scope}
	if issues := e10aIssues(valid, pack); len(issues) != 0 {
		t.Fatalf("valid accreditation issues = %+v", issues)
	}
	cases := []struct {
		name    string
		profile Profile
		pointer string
	}{
		{"blank number", Profile{Subtype: &subtype, AccreditationNumber: &blank}, "/profile/accreditation_number"},
		{"long number", Profile{Subtype: &subtype, AccreditationNumber: &tooLong}, "/profile/accreditation_number"},
		{"invalid start", Profile{Subtype: &subtype, AccreditationNumber: &number, AccreditationValidFrom: &badDate}, "/profile/accreditation_valid_from"},
		{"missing until", Profile{Subtype: &subtype, AccreditationNumber: &number, AccreditationValidFrom: &from}, "/profile/accreditation_valid_until"},
		{"until not after from", Profile{Subtype: &subtype, AccreditationNumber: &number,
			AccreditationValidFrom: &from, AccreditationValidUntil: &from}, "/profile/accreditation_valid_until"},
		{"bad scope", Profile{Subtype: &subtype, AccreditationNumber: &number, AccreditationValidFrom: &from,
			AccreditationValidUntil: &until, ExemptionScope: &badScope}, "/profile/exemption_scope"},
		{"blank scope", Profile{Subtype: &subtype, AccreditationNumber: &number, AccreditationValidFrom: &from,
			AccreditationValidUntil: &until, ExemptionScope: &blank}, "/profile/exemption_scope"},
		{"missing subtype", Profile{AccreditationNumber: &number, AccreditationValidFrom: &from,
			AccreditationValidUntil: &until, ExemptionScope: &scope}, "/profile/subtype"},
		{"no policy", Profile{Subtype: &noPolicy, AccreditationNumber: &number, AccreditationValidFrom: &from,
			AccreditationValidUntil: &until, ExemptionScope: &scope}, "/profile/accreditation_number"},
	}
	for _, tc := range cases {
		issues := e10aIssues(tc.profile, pack)
		found := false
		for _, issue := range issues {
			if issue.Pointer == tc.pointer {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("%s: issues = %+v, want pointer %s", tc.name, issues, tc.pointer)
		}
	}
	if len(e10aIssues(Profile{}, pack)) != 0 {
		t.Fatal("empty profile must not produce accreditation issues")
	}
}
