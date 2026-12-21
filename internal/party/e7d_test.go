package party

import "testing"

func TestE7dRelationshipOwnershipPercentValidation(t *testing.T) {
	t.Parallel()
	pack := e7aPack(t)
	cases := []struct {
		name     string
		kind     string
		percent  string
		pointer  string
		reason   string
	}{
		{name: "parent with percent", kind: "parent", percent: "50"},
		{name: "parent full percent", kind: "parent", percent: "100"},
		{name: "parent fractional percent", kind: "parent", percent: "12.5"},
		{name: "percent over 100", kind: "parent", percent: "100.01",
			pointer: "/profile/relationships/0/ownership_percent", reason: "invalid_percent"},
		{name: "zero percent", kind: "parent", percent: "0",
			pointer: "/profile/relationships/0/ownership_percent", reason: "invalid_percent"},
		{name: "negative percent", kind: "parent", percent: "-1",
			pointer: "/profile/relationships/0/ownership_percent", reason: "invalid_percent"},
		{name: "too many decimals", kind: "parent", percent: "1.234",
			pointer: "/profile/relationships/0/ownership_percent", reason: "invalid_percent"},
		{name: "percent on subsidiary", kind: "subsidiary", percent: "50",
			pointer: "/profile/relationships/0/ownership_percent", reason: "not_allowed"},
		{name: "percent on vat group", kind: "vat_group", percent: "50",
			pointer: "/profile/relationships/0/ownership_percent", reason: "not_allowed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			profile := Profile{Relationships: []Relationship{e7bRelationshipFixture()}}
			profile.Relationships[0].Kind = tc.kind
			profile.Relationships[0].OwnershipPercent = tc.percent
			issues := issueList{}
			validateRelationships(&profile, pack, &issues)
			if tc.pointer == "" {
				if len(issues) != 0 {
					t.Fatalf("issues = %+v, want none", issues)
				}
				return
			}
			if !hasIssue(issues, tc.pointer, tc.reason) {
				t.Fatalf("issues = %+v, want %s/%s", issues, tc.pointer, tc.reason)
			}
		})
	}
}
